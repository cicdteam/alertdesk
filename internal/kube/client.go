// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

// Package kube is the only path from alertdesk to a Kubernetes cluster. It is
// read-only and exposes no method that can issue an unscoped LIST: pods are
// listed by namespace and label selector, by node or by IP, events by one
// object, EndpointSlices by service, and Gateway API routes only by get.
// Returned values are built field by field, so env, args, commands, volumes
// and unlisted annotations never leave the package.
package kube

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/netip"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	"k8s.io/client-go/util/flowcontrol"

	"github.com/cicdteam/alertdesk/internal/config"
)

// Errors returned by Client methods; use errors.Is.
var (
	ErrNotFound  = errors.New("not found")
	ErrForbidden = errors.New("forbidden")
	// ErrUnauthorized is a rejected credential (401), such as an expired
	// token: the whole cluster is unreadable, not one object.
	ErrUnauthorized = errors.New("unauthorized")
	ErrUnavailable  = errors.New("kubernetes API unavailable") // transport error, timeout, 5xx, 429
)

const (
	maxMessage      = 1024
	maxEvents       = 500 // per object
	maxNotReadyPods = 10
	protobuf        = "application/vnd.kubernetes.protobuf"
	maxBody         = 32 << 20 // of one answer, decompressed; a list of 500 pods is a few MiB
)

// Options configures a Client.
type Options struct {
	Cluster string
	Keys    []string // labels and annotations kept besides app.kubernetes.io/name, app.kubernetes.io/instance, app
	Metrics *Metrics // nil: no instrumentation
}

// LogOptions selects the part of a container log to read.
type LogOptions struct {
	Previous              bool
	TailLines, LimitBytes int64
	Since                 time.Time // zero: none
}

// EventQuery selects the events of one object: UID for namespaced objects,
// Kind and Name for nodes (with Namespace "default").
type EventQuery struct{ Namespace, Kind, Name, UID string }

// Client reads one cluster. It is safe for concurrent use.
type Client struct {
	cs   kubernetes.Interface
	dyn  dynamic.Interface
	keep map[string]bool
}

// New builds a Client from the cluster's access settings.
func New(k config.Kubernetes, o Options) (*Client, error) {
	var cfg *rest.Config
	if k.KubeconfigFile != "" {
		var err error
		if cfg, err = clientcmd.BuildConfigFromFlags("", k.KubeconfigFile); err != nil {
			return nil, fmt.Errorf("loading kubeconfig: %w", err)
		}
	} else {
		cfg = &rest.Config{
			Host:            k.APIURL,
			BearerTokenFile: k.TokenFile,
			TLSClientConfig: rest.TLSClientConfig{CAFile: k.CAFile},
		}
	}
	cfg.QPS, cfg.Burst, cfg.Timeout = k.QPS, k.Burst, k.Timeout
	// One bucket for the typed and the dynamic client: QPS and burst are per cluster.
	cfg.RateLimiter = flowcontrol.NewTokenBucketRateLimiter(k.QPS, k.Burst)
	cfg.UserAgent = "alertdesk"
	if m := o.Metrics; m != nil {
		cfg.Wrap(func(rt http.RoundTripper) http.RoundTripper {
			cnt := m.requests.MustCurryWith(prometheus.Labels{"cluster": o.Cluster})
			dur := m.duration.MustCurryWith(prometheus.Labels{"cluster": o.Cluster})
			return promhttp.InstrumentRoundTripperDuration(dur, promhttp.InstrumentRoundTripperCounter(cnt, rt))
		})
	}
	// For both clients, and around the metrics, which so count a redirect.
	cfg.Wrap(func(rt http.RoundTripper) http.RoundTripper { return guard{rt} })

	// The CRDs of Gateway API have no protobuf encoding: the dynamic client gets JSON.
	dcfg := rest.CopyConfig(cfg)
	dcfg.ContentType, dcfg.AcceptContentTypes = "application/json", "application/json"
	dyn, err := dynamic.NewForConfig(dcfg)
	if err != nil {
		return nil, fmt.Errorf("creating dynamic client: %w", err)
	}
	cfg.ContentType, cfg.AcceptContentTypes = protobuf, protobuf+",application/json"
	cs, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return nil, fmt.Errorf("creating client: %w", err)
	}

	keep := map[string]bool{"app.kubernetes.io/name": true, "app.kubernetes.io/instance": true, "app": true}
	for _, key := range o.Keys {
		keep[key] = true
	}
	return &Client{cs: cs, dyn: dyn, keep: keep}, nil
}

// guard is a transport that refuses redirects and fails an answer over maxBody.
// The API server sends neither for what alertdesk reads.
type guard struct{ rt http.RoundTripper }

func (g guard) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := g.rt.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode/100 == 3 {
		_ = resp.Body.Close()
		return nil, fmt.Errorf("redirect refused: HTTP %d", resp.StatusCode)
	}
	resp.Body = &limitedBody{ReadCloser: resp.Body, left: maxBody}
	return resp, nil
}

// limitedBody fails once more than left bytes were read: a silent end would
// pass for the whole answer.
type limitedBody struct {
	io.ReadCloser
	left int64
}

func (b *limitedBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if b.left -= int64(n); b.left < 0 {
		return n, fmt.Errorf("answer over %d MiB", maxBody>>20)
	}
	return n, err
}

// mapErr turns a client-go error into one of the package sentinels.
func mapErr(err error) error {
	var status apierrors.APIStatus
	switch {
	case err == nil:
		return nil
	case apierrors.IsNotFound(err):
		return fmt.Errorf("%w: %v", ErrNotFound, err)
	case apierrors.IsForbidden(err):
		return fmt.Errorf("%w: %v", ErrForbidden, err)
	case apierrors.IsUnauthorized(err):
		return fmt.Errorf("%w: %v", ErrUnauthorized, err)
	case errors.Is(err, context.Canceled):
		return err
	case apierrors.IsTooManyRequests(err), apierrors.IsServerTimeout(err), apierrors.IsTimeout(err),
		apierrors.IsInternalError(err), apierrors.IsServiceUnavailable(err),
		errors.Is(err, context.DeadlineExceeded), !errors.As(err, &status), status.Status().Code >= 500:
		return fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	return fmt.Errorf("kubernetes API: %w", err)
}

func checkNS(ns string) error {
	if errs := validation.IsDNS1123Label(ns); len(errs) > 0 {
		return fmt.Errorf("invalid namespace %q: %s", ns, errs[0])
	}
	return nil
}

func checkName(name string) error {
	if errs := validation.IsDNS1123Subdomain(name); len(errs) > 0 {
		return fmt.Errorf("invalid name %q: %s", name, errs[0])
	}
	return nil
}

func checkNSName(ns, name string) error {
	if err := checkNS(ns); err != nil {
		return err
	}
	return checkName(name)
}

// labelSelector builds a non-empty validated label selector.
func labelSelector(set map[string]string) (string, error) {
	if len(set) == 0 {
		return "", errors.New("empty label selector would list a whole namespace")
	}
	s, err := labels.ValidatedSelectorFromSet(set)
	if err != nil {
		return "", fmt.Errorf("invalid label selector: %w", err)
	}
	return s.String(), nil
}

// Pod returns one pod.
func (c *Client) Pod(ctx context.Context, ns, name string) (Pod, error) {
	if err := checkNSName(ns, name); err != nil {
		return Pod{}, err
	}
	p, err := c.cs.CoreV1().Pods(ns).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return Pod{}, mapErr(err)
	}
	return c.pod(p), nil
}

// maxListPods bounds a pod list by label selector, so a storm of snapshots of
// huge workloads cannot load the API server or this process with tens of
// thousands of pods. ponytail: fixed cap, a config value if someone needs more.
const maxListPods = 500

// Pods lists the pods of a namespace matching a non-empty label selector, at
// most maxListPods of them; more reports that further pods match. The list is
// paged (no resourceVersion): a list with resourceVersion "0" may be served
// from the watch cache, which can ignore the limit.
func (c *Client) Pods(ctx context.Context, ns string, selector map[string]string) (pods []Pod, more bool, err error) {
	if err := checkNS(ns); err != nil {
		return nil, false, err
	}
	sel, err := labelSelector(selector)
	if err != nil {
		return nil, false, err
	}
	return c.listPods(ctx, ns, metav1.ListOptions{LabelSelector: sel, Limit: maxListPods})
}

// PodsOnNode lists the pods scheduled on a node, across namespaces. Unlike
// Pods it is not capped: a node runs at most its kubelet's max-pods (110 by
// default), and resourceVersion "0" lets the watch cache answer from memory,
// where a paged list could read every pod of the cluster from etcd.
func (c *Client) PodsOnNode(ctx context.Context, node string) ([]Pod, error) {
	if err := checkName(node); err != nil {
		return nil, err
	}
	fs := fields.OneTermEqualSelector("spec.nodeName", node).String()
	pods, _, err := c.listPods(ctx, metav1.NamespaceAll, metav1.ListOptions{FieldSelector: fs, ResourceVersion: "0"})
	return pods, err
}

// PodsByIP lists the pods with the given IP, across namespaces; like
// PodsOnNode it is answered by the watch cache and not capped.
func (c *Client) PodsByIP(ctx context.Context, ip string) ([]Pod, error) {
	addr, err := netip.ParseAddr(ip)
	if err != nil {
		return nil, fmt.Errorf("invalid pod IP %q: %w", ip, err)
	}
	fs := fields.OneTermEqualSelector("status.podIP", addr.String()).String()
	pods, _, err := c.listPods(ctx, metav1.NamespaceAll, metav1.ListOptions{FieldSelector: fs, ResourceVersion: "0"})
	return pods, err
}

// FirstPods lists at most n pods of one namespace without a selector. more
// reports that the namespace has further pods. It is the only selector-less
// LIST; it is paged (no resourceVersion) so the server honors the limit.
func (c *Client) FirstPods(ctx context.Context, ns string, n int64) (pods []Pod, more bool, err error) {
	if err := checkNS(ns); err != nil {
		return nil, false, err
	}
	if n < 1 {
		return nil, false, errors.New("limit must be positive")
	}
	l, err := c.cs.CoreV1().Pods(ns).List(ctx, metav1.ListOptions{Limit: n})
	if err != nil {
		return nil, false, mapErr(err)
	}
	for i := range l.Items {
		pods = append(pods, c.pod(&l.Items[i]))
	}
	return pods, l.Continue != "", nil
}

// listPods lists pods; more reports that a limited list was cut.
func (c *Client) listPods(ctx context.Context, ns string, o metav1.ListOptions) (pods []Pod, more bool, err error) {
	l, err := c.cs.CoreV1().Pods(ns).List(ctx, o)
	if err != nil {
		return nil, false, mapErr(err)
	}
	pods = make([]Pod, 0, len(l.Items))
	for i := range l.Items {
		pods = append(pods, c.pod(&l.Items[i]))
	}
	return pods, l.Continue != "", nil
}

// Node returns one node.
func (c *Client) Node(ctx context.Context, name string) (Node, error) {
	if err := checkName(name); err != nil {
		return Node{}, err
	}
	n, err := c.cs.CoreV1().Nodes().Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return Node{}, mapErr(err)
	}
	out := Node{Name: n.Name, UID: string(n.UID), Unschedulable: n.Spec.Unschedulable, Conditions: nodeConditions(n.Status.Conditions)}
	for _, t := range n.Spec.Taints {
		s := t.Key
		if t.Value != "" {
			s += "=" + t.Value
		}
		out.Taints = append(out.Taints, s+":"+string(t.Effect))
	}
	for _, a := range n.Status.Addresses {
		if a.Type == corev1.NodeInternalIP {
			out.InternalIPs = append(out.InternalIPs, a.Address)
		}
	}
	return out, nil
}

// Events lists the events of one object, at most maxEvents of them.
func (c *Client) Events(ctx context.Context, q EventQuery) ([]Event, error) {
	if err := checkNS(q.Namespace); err != nil {
		return nil, err
	}
	var fs fields.Selector
	switch {
	case q.UID != "":
		fs = fields.OneTermEqualSelector("involvedObject.uid", q.UID)
	case q.Kind != "" && q.Name != "":
		if err := checkName(q.Name); err != nil {
			return nil, err
		}
		fs = fields.AndSelectors(
			fields.OneTermEqualSelector("involvedObject.kind", q.Kind),
			fields.OneTermEqualSelector("involvedObject.name", q.Name))
	default:
		return nil, errors.New("event query needs a uid or a kind and name")
	}
	// Events have no watch cache: the limit makes the API server read etcd in
	// bounded chunks. ponytail: the rest of a longer list is dropped.
	l, err := c.cs.CoreV1().Events(q.Namespace).List(ctx, metav1.ListOptions{FieldSelector: fs.String(), ResourceVersion: "0", Limit: maxEvents})
	if err != nil {
		return nil, mapErr(err)
	}
	out := make([]Event, 0, len(l.Items))
	for _, e := range l.Items {
		ev := Event{
			Object:  e.InvolvedObject.Kind + "/" + e.InvolvedObject.Name,
			Type:    e.Type,
			Reason:  e.Reason,
			Message: truncate(e.Message),
			Count:   e.Count,
			First:   e.FirstTimestamp.UTC(),
			Last:    e.LastTimestamp.UTC(),
		}
		if ev.First.IsZero() {
			ev.First = e.EventTime.UTC()
		}
		if s := e.Series; s != nil {
			ev.Count = s.Count
			ev.Last = s.LastObservedTime.UTC()
		} else if ev.Last.IsZero() {
			ev.Last = e.EventTime.UTC()
		}
		out = append(out, ev)
	}
	return out, nil
}

// Workload returns a controller or HorizontalPodAutoscaler.
func (c *Client) Workload(ctx context.Context, kind, ns, name string) (Workload, error) {
	if err := checkNSName(ns, name); err != nil {
		return Workload{}, err
	}
	w := Workload{Kind: kind, Namespace: ns, Name: name}
	meta, sel, err := c.fetchWorkload(ctx, &w)
	if err != nil {
		return Workload{}, err
	}
	w.UID, w.Generation, w.Created = string(meta.UID), meta.Generation, meta.CreationTimestamp.UTC()
	w.Owner = controllerOf(meta.OwnerReferences)
	w.Labels, w.Annotations = c.filter(meta.Labels), c.filter(meta.Annotations)
	w.Selector = map[string]string{}
	if sel != nil && len(sel.MatchExpressions) == 0 {
		for k, v := range sel.MatchLabels {
			w.Selector[k] = v
		}
	}
	return w, nil
}

// fetchWorkload gets the object of w.Kind and fills the kind-specific fields of w.
func (c *Client) fetchWorkload(ctx context.Context, w *Workload) (meta *metav1.ObjectMeta, sel *metav1.LabelSelector, err error) {
	ns, name := w.Namespace, w.Name
	switch w.Kind {
	case "Deployment":
		var o *appsv1.Deployment
		if o, err = c.cs.AppsV1().Deployments(ns).Get(ctx, name, metav1.GetOptions{}); err == nil {
			meta, sel = &o.ObjectMeta, o.Spec.Selector
			w.ObservedGeneration, w.ReadyReplicas = o.Status.ObservedGeneration, o.Status.ReadyReplicas
			w.Replicas = ptrOr(o.Spec.Replicas, 1)
		}
	case "StatefulSet":
		var o *appsv1.StatefulSet
		if o, err = c.cs.AppsV1().StatefulSets(ns).Get(ctx, name, metav1.GetOptions{}); err == nil {
			meta, sel = &o.ObjectMeta, o.Spec.Selector
			w.ObservedGeneration, w.ReadyReplicas = o.Status.ObservedGeneration, o.Status.ReadyReplicas
			w.Replicas = ptrOr(o.Spec.Replicas, 1)
		}
	case "DaemonSet":
		var o *appsv1.DaemonSet
		if o, err = c.cs.AppsV1().DaemonSets(ns).Get(ctx, name, metav1.GetOptions{}); err == nil {
			meta, sel = &o.ObjectMeta, o.Spec.Selector
			w.ObservedGeneration, w.ReadyReplicas = o.Status.ObservedGeneration, o.Status.NumberReady
			w.Replicas = o.Status.DesiredNumberScheduled
		}
	case "ReplicaSet":
		var o *appsv1.ReplicaSet
		if o, err = c.cs.AppsV1().ReplicaSets(ns).Get(ctx, name, metav1.GetOptions{}); err == nil {
			meta, sel = &o.ObjectMeta, o.Spec.Selector
			w.ObservedGeneration, w.ReadyReplicas = o.Status.ObservedGeneration, o.Status.ReadyReplicas
			w.Replicas = ptrOr(o.Spec.Replicas, 1)
		}
	case "Job":
		o, jerr := c.cs.BatchV1().Jobs(ns).Get(ctx, name, metav1.GetOptions{})
		if err = jerr; err == nil {
			meta, sel = &o.ObjectMeta, o.Spec.Selector
			w.Replicas = ptrOr(o.Spec.Parallelism, 1)
			w.ReadyReplicas = ptrOr(o.Status.Ready, 0)
		}
	case "HorizontalPodAutoscaler":
		o, herr := c.cs.AutoscalingV2().HorizontalPodAutoscalers(ns).Get(ctx, name, metav1.GetOptions{})
		if err = herr; err == nil {
			meta = &o.ObjectMeta
			w.Replicas = o.Status.DesiredReplicas
			w.ScaleTarget = OwnerRef{Kind: o.Spec.ScaleTargetRef.Kind, Name: o.Spec.ScaleTargetRef.Name}
		}
	default:
		return nil, nil, fmt.Errorf("unsupported workload kind %q", w.Kind)
	}
	if err != nil {
		return nil, nil, mapErr(err)
	}
	return meta, sel, nil
}

// Revisions lists the ReplicaSets of a Deployment or the ControllerRevisions
// of a StatefulSet or DaemonSet, newest first. Other kinds return nil.
func (c *Client) Revisions(ctx context.Context, w Workload) ([]Revision, error) {
	if w.Kind != "Deployment" && w.Kind != "StatefulSet" && w.Kind != "DaemonSet" {
		return nil, nil
	}
	if err := checkNSName(w.Namespace, w.Name); err != nil {
		return nil, err
	}
	sel, err := labelSelector(w.Selector)
	if err != nil {
		return nil, err
	}
	o := metav1.ListOptions{LabelSelector: sel, ResourceVersion: "0"}
	var out []Revision
	if w.Kind == "Deployment" {
		out, err = c.replicaSetRevisions(ctx, w, o)
	} else {
		out, err = c.controllerRevisions(ctx, w, o)
	}
	if err != nil {
		return nil, err
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Revision > out[j].Revision })
	return out, nil
}

func (c *Client) replicaSetRevisions(ctx context.Context, w Workload, o metav1.ListOptions) ([]Revision, error) {
	l, err := c.cs.AppsV1().ReplicaSets(w.Namespace).List(ctx, o)
	if err != nil {
		return nil, mapErr(err)
	}
	var out []Revision
	for _, rs := range l.Items {
		if own := controllerOf(rs.OwnerReferences); own.Kind != w.Kind || own.Name != w.Name {
			continue
		}
		rev, _ := strconv.ParseInt(rs.Annotations["deployment.kubernetes.io/revision"], 10, 64)
		r := Revision{Name: rs.Name, UID: string(rs.UID), Revision: rev, Created: rs.CreationTimestamp.UTC(), Replicas: rs.Status.Replicas}
		for _, ct := range rs.Spec.Template.Spec.Containers {
			r.Images = append(r.Images, ct.Image)
		}
		out = append(out, r)
	}
	return out, nil
}

func (c *Client) controllerRevisions(ctx context.Context, w Workload, o metav1.ListOptions) ([]Revision, error) {
	l, err := c.cs.AppsV1().ControllerRevisions(w.Namespace).List(ctx, o)
	if err != nil {
		return nil, mapErr(err)
	}
	var out []Revision
	for _, cr := range l.Items {
		if own := controllerOf(cr.OwnerReferences); own.Kind != w.Kind || own.Name != w.Name {
			continue
		}
		out = append(out, Revision{Name: cr.Name, Revision: cr.Revision, Created: cr.CreationTimestamp.UTC(), Images: revisionImages(cr.Data.Raw)})
	}
	return out, nil
}

// revisionImages reads container images from a stored pod template patch.
func revisionImages(raw []byte) []string {
	var d struct {
		Spec struct {
			Template struct {
				Spec struct {
					Containers []struct {
						Image string `json:"image"`
					} `json:"containers"`
				} `json:"spec"`
			} `json:"template"`
		} `json:"spec"`
	}
	if json.Unmarshal(raw, &d) != nil {
		return nil
	}
	var imgs []string
	for _, ct := range d.Spec.Template.Spec.Containers {
		imgs = append(imgs, ct.Image)
	}
	return imgs
}

// Service returns spec.selector of a service.
func (c *Client) Service(ctx context.Context, ns, name string) (map[string]string, error) {
	if err := checkNSName(ns, name); err != nil {
		return nil, err
	}
	s, err := c.cs.CoreV1().Services(ns).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return nil, mapErr(err)
	}
	out := make(map[string]string, len(s.Spec.Selector))
	for k, v := range s.Spec.Selector {
		out[k] = v
	}
	return out, nil
}

// Log reads the log of one container. It is returned as the API sends it; the
// caller bounds it with LimitBytes and sanitizes it. A previous log of a
// container that never terminated, or a log of a run that was cleaned up, is
// ErrNotFound.
func (c *Client) Log(ctx context.Context, ns, pod, container string, o LogOptions) (string, error) {
	if err := checkNSName(ns, pod); err != nil {
		return "", err
	}
	po := &corev1.PodLogOptions{Container: container, Previous: o.Previous}
	if o.TailLines > 0 {
		po.TailLines = &o.TailLines
	}
	if o.LimitBytes > 0 {
		po.LimitBytes = &o.LimitBytes
	}
	if !o.Since.IsZero() {
		t := metav1.NewTime(o.Since)
		po.SinceTime = &t
	}
	// Stream, unlike DoRaw, decodes an error Status, so its message is readable.
	rc, err := c.cs.CoreV1().Pods(ns).GetLogs(pod, po).Stream(ctx)
	if err != nil {
		if previousGone(err) {
			return "", fmt.Errorf("%w: %v", ErrNotFound, err)
		}
		return "", mapErr(err)
	}
	defer func() { _ = rc.Close() }()
	var r io.Reader = rc
	if o.LimitBytes > 0 {
		// One byte past the limit lets the caller see that the log was cut.
		r = io.LimitReader(rc, o.LimitBytes+1)
	}
	b, err := io.ReadAll(r)
	if err != nil {
		return "", mapErr(err)
	}
	// The kubelet answers 200 with this line for a run whose log file is gone.
	if bytes.HasPrefix(b, []byte("unable to retrieve container logs for ")) && bytes.Count(b, []byte("\n")) <= 1 {
		return "", fmt.Errorf("%w: %s", ErrNotFound, bytes.TrimSpace(b))
	}
	return string(b), nil
}

// previousGone reports the kubelet's 400 for a previous log that does not exist.
func previousGone(err error) bool {
	var st apierrors.APIStatus
	if !apierrors.IsBadRequest(err) || !errors.As(err, &st) {
		return false
	}
	msg := st.Status().Message
	return strings.HasPrefix(msg, "previous terminated container ") && strings.HasSuffix(msg, " not found")
}

// Endpoints summarizes the EndpointSlices of a service.
func (c *Client) Endpoints(ctx context.Context, ns, service string) (Endpoints, error) {
	if err := checkNSName(ns, service); err != nil {
		return Endpoints{}, err
	}
	sel, err := labelSelector(map[string]string{"kubernetes.io/service-name": service})
	if err != nil {
		return Endpoints{}, err
	}
	l, err := c.cs.DiscoveryV1().EndpointSlices(ns).List(ctx, metav1.ListOptions{LabelSelector: sel, ResourceVersion: "0"})
	if err != nil {
		return Endpoints{}, mapErr(err)
	}
	var out Endpoints
	for _, s := range l.Items {
		for _, e := range s.Endpoints {
			switch {
			case e.Conditions.Terminating != nil && *e.Conditions.Terminating:
				out.Terminating++
			case e.Conditions.Ready == nil || *e.Conditions.Ready:
				out.Ready++
			default:
				out.NotReady++
				if e.TargetRef != nil && len(out.NotReadyPods) < maxNotReadyPods {
					out.NotReadyPods = append(out.NotReadyPods, e.TargetRef.Name)
				}
			}
		}
	}
	return out, nil
}

// Route returns the backendRefs of an HTTPRoute or GRPCRoute.
func (c *Client) Route(ctx context.Context, kind, ns, name string) (Route, error) {
	var resource string
	switch kind {
	case "HTTPRoute":
		resource = "httproutes"
	case "GRPCRoute":
		resource = "grpcroutes"
	default:
		return Route{}, fmt.Errorf("unsupported route kind %q", kind)
	}
	if err := checkNSName(ns, name); err != nil {
		return Route{}, err
	}
	gvr := schema.GroupVersionResource{Group: "gateway.networking.k8s.io", Version: "v1", Resource: resource}
	u, err := c.dyn.Resource(gvr).Namespace(ns).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return Route{}, mapErr(err)
	}
	rules, _, _ := unstructured.NestedSlice(u.Object, "spec", "rules")
	out := Route{Kind: kind, Namespace: ns, Name: name}
	for _, r := range rules {
		rule, _ := r.(map[string]any)
		refs, _, _ := unstructured.NestedSlice(rule, "backendRefs")
		var brs []BackendRef
		for _, x := range refs {
			ref, _ := x.(map[string]any)
			var b BackendRef
			b.Kind, _, _ = unstructured.NestedString(ref, "kind")
			b.Namespace, _, _ = unstructured.NestedString(ref, "namespace")
			b.Name, _, _ = unstructured.NestedString(ref, "name")
			port, _, _ := unstructured.NestedInt64(ref, "port")
			if port > 0 && port <= math.MaxUint16 {
				b.Port = int32(port)
			}
			brs = append(brs, b)
		}
		out.Rules = append(out.Rules, brs)
	}
	return out, nil
}

func (c *Client) pod(p *corev1.Pod) Pod {
	out := Pod{
		Namespace: p.Namespace, Name: p.Name, UID: string(p.UID),
		Node: p.Spec.NodeName, Phase: string(p.Status.Phase), IP: p.Status.PodIP,
		HostNetwork: p.Spec.HostNetwork,
		Created:     p.CreationTimestamp.UTC(),
		Owner:       controllerOf(p.OwnerReferences),
		Labels:      c.filter(p.Labels),
		Annotations: c.filter(p.Annotations),
	}
	for _, cd := range p.Status.Conditions {
		out.Conditions = append(out.Conditions, Condition{
			Type: string(cd.Type), Status: string(cd.Status), Reason: cd.Reason,
			Message: truncate(cd.Message), LastTransition: cd.LastTransitionTime.UTC(),
		})
	}
	for _, sc := range p.Spec.Containers {
		ct := Container{Name: sc.Name, Image: sc.Image, Requests: resources(sc.Resources.Requests), Limits: resources(sc.Resources.Limits)}
		if i := slices.IndexFunc(p.Status.ContainerStatuses, func(s corev1.ContainerStatus) bool { return s.Name == sc.Name }); i >= 0 {
			st := p.Status.ContainerStatuses[i]
			ct.Ready, ct.RestartCount = st.Ready, st.RestartCount
			switch s := st.State; {
			case s.Running != nil:
				ct.State = "running"
			case s.Waiting != nil:
				ct.State, ct.StateReason, ct.StateMessage = "waiting", s.Waiting.Reason, truncate(s.Waiting.Message)
			case s.Terminated != nil:
				ct.State, ct.StateReason, ct.StateMessage = "terminated", s.Terminated.Reason, truncate(s.Terminated.Message)
			}
			if t := st.LastTerminationState.Terminated; t != nil {
				ct.LastTerminated = &Terminated{Reason: t.Reason, ExitCode: t.ExitCode, StartedAt: t.StartedAt.UTC(), FinishedAt: t.FinishedAt.UTC()}
			}
		}
		out.Containers = append(out.Containers, ct)
	}
	return out
}

func nodeConditions(cs []corev1.NodeCondition) []Condition {
	var out []Condition
	for _, cd := range cs {
		out = append(out, Condition{
			Type: string(cd.Type), Status: string(cd.Status), Reason: cd.Reason,
			Message: truncate(cd.Message), LastTransition: cd.LastTransitionTime.UTC(),
		})
	}
	return out
}

// resources keeps cpu and memory only; nil when neither is set.
func resources(rl corev1.ResourceList) map[string]string {
	var out map[string]string
	for _, name := range []corev1.ResourceName{corev1.ResourceCPU, corev1.ResourceMemory} {
		if q, ok := rl[name]; ok {
			if out == nil {
				out = make(map[string]string, 2)
			}
			out[string(name)] = q.String()
		}
	}
	return out
}

func controllerOf(refs []metav1.OwnerReference) OwnerRef {
	for _, r := range refs {
		if r.Controller != nil && *r.Controller {
			return OwnerRef{Kind: r.Kind, Name: r.Name}
		}
	}
	return OwnerRef{}
}

// filter keeps only configured keys; nil when none match.
func (c *Client) filter(m map[string]string) map[string]string {
	var out map[string]string
	for k, v := range m {
		if c.keep[k] {
			if out == nil {
				out = make(map[string]string)
			}
			out[k] = v
		}
	}
	return out
}

func ptrOr[T any](p *T, def T) T {
	if p == nil {
		return def
	}
	return *p
}

// truncate cuts s to maxMessage bytes on a rune boundary.
func truncate(s string) string {
	if len(s) <= maxMessage {
		return s
	}
	cut := maxMessage
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}
