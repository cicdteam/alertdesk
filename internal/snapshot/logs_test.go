// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package snapshot

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/cicdteam/alertdesk/internal/kube"
)

func TestCleanLog(t *testing.T) {
	const in = "\x1b[31mERR\x1b[0m line\r\n\x00tab\tok\x07"
	if got, want := CleanLog(in), "ERR line\ntab\tok"; got != want {
		t.Errorf("CleanLog(%q) = %q, want %q", in, got, want)
	}
	if got, want := CleanLog("a\x1b]0;title\x07b\x7fc"), "abc"; got != want {
		t.Errorf("CleanLog(osc) = %q, want %q", got, want)
	}
	// An OSC 8 hyperlink ends with ST (ESC \\); a later BEL must not eat the lines between.
	const link = "\x1b]8;;https://example.com\x1b\\docs\x1b]8;;\x1b\\\nnext line\x07"
	if got, want := CleanLog(link), "docs\nnext line"; got != want {
		t.Errorf("CleanLog(%q) = %q, want %q", link, got, want)
	}
}

// The card is for the newest lines: a log over LogBytes loses its start, from
// a line boundary, and keeps the crash line.
func TestCollectLogCutToLogBytes(t *testing.T) {
	f := apiFake(0)
	f.addPod(kube.Pod{Namespace: "shop", Name: "p", Containers: []kube.Container{restarted("api")}})
	var b strings.Builder
	for i := range 20 {
		fmt.Fprintf(&b, "{\"level\":\"info\",\"msg\":\"request %02d\"}\n", i)
	}
	b.WriteString("panic: runtime error\n")
	f.logs["shop/p/api"] = b.String()
	lim := testLim
	lim.LogBytes = 100
	r, err := Collect(t.Context(), f, podPlan("p"), testAlert(), lim, t0)
	if err != nil {
		t.Fatal(err)
	}
	const want = "{\"level\":\"info\",\"msg\":\"request 18\"}\n{\"level\":\"info\",\"msg\":\"request 19\"}\npanic: runtime error\n"
	if v := r.Doc.Logs.Data; len(v) != 1 || v[0].Text != want || !v[0].Truncated {
		t.Errorf("Logs = %+v, want one truncated view with text %q", r.Doc.Logs, want)
	}
}

func TestCollectLogFailuresStayOffTheBreaker(t *testing.T) {
	for _, err := range []error{kube.ErrUnavailable, fmt.Errorf("reading log: %w", context.DeadlineExceeded)} {
		f := apiFake(0)
		f.addPod(kube.Pod{Namespace: "shop", Name: "p", Containers: []kube.Container{restarted("api"), restarted("side")}})
		f.errs = map[string]error{"Log": err}
		r := collect(t, f, podPlan("p"))
		if len(f.logCalls) != 1 {
			t.Errorf("Log error %v: calls = %d, want 1 (stop after the first)", err, len(f.logCalls))
		}
		if l := r.Doc.Logs; l.Status != PartError || l.Error == "" {
			t.Errorf("Log error %v: Logs = %+v, want error with the reason", err, l)
		}
		if r.Unavailable {
			t.Errorf("Log error %v: Unavailable = true, want logs kept off the breaker", err)
		}
	}
}

func TestCollectLogCallsHaveOwnDeadline(t *testing.T) {
	f := apiFake(0)
	f.addPod(kube.Pod{Namespace: "shop", Name: "p", Containers: []kube.Container{restarted("api"), restarted("side")}})
	f.logs["shop/p/api"], f.logs["shop/p/side"] = "a", "b"
	start := time.Now()
	collect(t, f, podPlan("p"))
	for _, c := range f.logCalls {
		if c.deadline.IsZero() || c.deadline.After(start.Add(logTimeout+time.Second)) {
			t.Errorf("Log %s deadline = %v, want within %v of the start", c.container, c.deadline, logTimeout)
		}
	}
}

func TestCollectPlanContainerLogFirst(t *testing.T) {
	f := apiFake(0)
	f.addPod(kube.Pod{Namespace: "shop", Name: "p", Containers: []kube.Container{restarted("side"), restarted("api")}})
	f.logs["shop/p/api"], f.logs["shop/p/side"] = "a", "b"
	p := podPlan("p")
	p.Container = "api"
	lim := testLim
	lim.DetailPods = 1
	r, err := Collect(t.Context(), f, p, testAlert(), lim, t0)
	if err != nil {
		t.Fatal(err)
	}
	if len(f.logCalls) != 1 || f.logCalls[0].container != "api" || r.Doc.Logs.Data[0].Container != "api" {
		t.Errorf("Log calls = %+v, want the plan's container api first", f.logCalls)
	}
}

func restarted(name string) kube.Container {
	return kube.Container{Name: name, RestartCount: 2, LastTerminated: &kube.Terminated{Reason: "Error"}}
}

func TestCollectPreviousLogs(t *testing.T) {
	f := apiFake(0)
	f.addPod(kube.Pod{Namespace: "shop", Name: "p", Containers: []kube.Container{restarted("api"), restarted("side"), {Name: "ok", Ready: true}}})
	f.logs["shop/p/api"] = "\x1b[31mboom\x1b[0m"
	f.logs["shop/p/side"] = "bye"
	r := collect(t, f, podPlan("p"))
	if r.Doc.Logs.Status != PartOK || len(r.Doc.Logs.Data) != 2 {
		t.Fatalf("Logs = %+v, want two views", r.Doc.Logs)
	}
	for _, v := range r.Doc.Logs.Data {
		if !v.Previous || v.Pod != "p" {
			t.Errorf("view = %+v, want previous log of p", v)
		}
	}
	if got := r.Doc.Logs.Data[0].Text; got != "boom" {
		t.Errorf("Text = %q, want cleaned boom", got)
	}
	for _, c := range f.logCalls {
		if c.opts.TailLines != 200 || c.opts.LimitBytes != 1<<20 || !c.opts.Previous {
			t.Errorf("Log options = %+v, want previous, 200 lines, 1 MiB", c.opts)
		}
	}
	if len(f.logCalls) != 2 {
		t.Errorf("Log calls = %d, want 2", len(f.logCalls))
	}
}

func TestCollectLogTruncated(t *testing.T) {
	f := apiFake(0)
	f.addPod(kube.Pod{Namespace: "shop", Name: "p", Containers: []kube.Container{restarted("api")}})
	f.logs["shop/p/api"] = strings.Repeat("x", 100) + " panic: end" // one line, no newline
	lim := testLim
	lim.LogBytes, lim.LogLines = 20, 10
	r, err := Collect(t.Context(), f, podPlan("p"), testAlert(), lim, t0)
	if err != nil {
		t.Fatal(err)
	}
	if v := r.Doc.Logs.Data; len(v) != 1 || v[0].Text != "xxxxxxxxx panic: end" || !v[0].Truncated {
		t.Errorf("Logs = %+v, want one truncated view ending with the line's end", r.Doc.Logs)
	}
}

func TestCollectReporterLog(t *testing.T) {
	f := newKubeFake()
	f.nodes["w1"] = kube.Node{Name: "w1"}
	f.addPod(kube.Pod{Namespace: "ops", Name: "npd-1", Node: "w1", Owner: kube.OwnerRef{Kind: "DaemonSet", Name: "npd"}, Containers: []kube.Container{{Name: "node-problem-detector", Ready: true}}})
	f.logs["ops/npd-1/node-problem-detector"] = "disk error"
	p := Plan{Kind: TargetNone, NodeName: "w1", Reporter: &PodRef{Namespace: "ops", Name: "npd-1", Container: "node-problem-detector"}}
	r := collect(t, f, p)
	if len(r.Doc.Logs.Data) != 1 || r.Doc.Logs.Data[0].Previous || r.Doc.Logs.Data[0].Text != "disk error" {
		t.Fatalf("Logs = %+v, want one current log", r.Doc.Logs)
	}
	if got, want := f.logCalls[0].opts.Since, t0.Add(-5*time.Minute); !got.Equal(want) {
		t.Errorf("Since = %v, want %v", got, want)
	}

	g := apiFake(1)
	g.services["shop/api"] = appSel
	g.addPod(kube.Pod{Namespace: "ing", Name: "ctl-1", Containers: []kube.Container{{Name: "controller", Ready: true}}})
	g.logs["ing/ctl-1/controller"] = "everyone's traffic"
	r = collect(t, g, Plan{Kind: TargetService, Namespace: "shop", Name: "api", Reporter: &PodRef{Namespace: "ing", Name: "ctl-1", Container: "controller"}})
	for _, c := range g.logCalls {
		if c.pod == "ctl-1" {
			t.Errorf("Log calls = %+v, want none for the ingress controller", g.logCalls)
		}
	}
	if v := r.Doc.Logs.Data; r.Doc.Logs.Status != PartOK || len(v) != 1 || v[0].Pod != apiPod(0) || v[0].Previous {
		t.Errorf("Logs = %+v, want ok with the current log of %s only", r.Doc.Logs, apiPod(0))
	}
}

func TestCollectLogNotFoundIsStatus(t *testing.T) {
	f := apiFake(0)
	f.addPod(kube.Pod{Namespace: "shop", Name: "p", Containers: []kube.Container{restarted("api")}})
	if got := collect(t, f, podPlan("p")).Doc.Logs.Status; got != PartNotFound {
		t.Errorf("Logs.Status = %q, want not_found", got)
	}
}

func TestLogTargetsCurrentLogWithoutRestart(t *testing.T) {
	tg := Target{Focus: "api-2", Pods: []kube.Pod{
		{Namespace: "shop", Name: "api-1", Containers: []kube.Container{{Name: "api"}}},
		{Namespace: "shop", Name: "api-2", Containers: []kube.Container{{Name: "api"}}},
	}}
	got := logTargets(tg, "api", "", t0, testLim, t0)
	want := []logTarget{{ns: "shop", pod: "api-2", container: "api", opts: kube.LogOptions{Since: t0.Add(-10 * time.Minute)}}}
	if diff := cmp.Diff(want, got, cmp.AllowUnexported(logTarget{})); diff != "" {
		t.Errorf("logTargets() mismatch (-want +got):\n%s", diff)
	}
}

func TestLogTargetsNoCurrentLogWhenRestarted(t *testing.T) {
	tg := Target{Focus: "api-2", Pods: []kube.Pod{
		{Namespace: "shop", Name: "api-2", Containers: []kube.Container{restarted("api")}},
	}}
	got := logTargets(tg, "api", "", t0, testLim, t0)
	want := []logTarget{{ns: "shop", pod: "api-2", container: "api", opts: kube.LogOptions{Previous: true}}}
	if diff := cmp.Diff(want, got, cmp.AllowUnexported(logTarget{})); diff != "" {
		t.Errorf("logTargets() mismatch (-want +got):\n%s", diff)
	}
}

func TestLogTargetsCurrentLogFirstContainer(t *testing.T) {
	tg := Target{Pods: []kube.Pod{{Namespace: "shop", Name: "api-1", Containers: []kube.Container{{Name: "app"}, {Name: "sidecar"}}}}}
	got := logTargets(tg, "", "", t0, testLim, t0)
	if len(got) != 1 || got[0].pod != "api-1" || got[0].container != "app" {
		t.Errorf("logTargets() = %+v, want current log of api-1/app", got)
	}
}

func TestLogTargetsCurrentLogHealthyService(t *testing.T) {
	tg := Target{Pods: []kube.Pod{
		{Namespace: "shop", Name: "api-1", Containers: []kube.Container{{Name: "api", Ready: true}}},
		{Namespace: "shop", Name: "api-2", Containers: []kube.Container{{Name: "api", Ready: true}}},
	}}
	got := logTargets(tg, "api", "", t0, testLim, t0)
	if len(got) != 1 || got[0].pod != "api-1" || got[0].opts.Previous {
		t.Errorf("logTargets() = %+v, want current log of api-1", got)
	}
}

func TestLogTargetsNoCurrentLogWithoutPodsOrDetail(t *testing.T) {
	if got := logTargets(Target{}, "api", "", t0, testLim, t0); len(got) != 0 {
		t.Errorf("no pods: logTargets() = %+v, want none", got)
	}
	tg := Target{Pods: []kube.Pod{{Namespace: "shop", Name: "api-1", Containers: []kube.Container{{Name: "api"}}}}}
	lim := testLim
	lim.DetailPods = 0
	if got := logTargets(tg, "api", "", t0, lim, t0); len(got) != 0 {
		t.Errorf("DetailPods 0: logTargets() = %+v, want none", got)
	}
}

func TestLogTargetsCurrentLogKeepsReporter(t *testing.T) {
	tg := Target{
		Pods:     []kube.Pod{{Namespace: "shop", Name: "api-1", Containers: []kube.Container{{Name: "api"}}}},
		Reporter: &kube.Pod{Namespace: "ops", Name: "npd-1"},
	}
	got := logTargets(tg, "api", "node-problem-detector", t0, testLim, t0)
	if len(got) != 2 || got[0].pod != "api-1" || got[1].pod != "npd-1" {
		t.Errorf("logTargets() = %+v, want current log of api-1 then the reporter log", got)
	}
}

func TestLogTargetsCurrentLogSkipsPending(t *testing.T) {
	tg := Target{Pods: []kube.Pod{
		{Namespace: "shop", Name: "api-1", Phase: "Pending", Containers: []kube.Container{{Name: "api", State: "waiting"}}},
		{Namespace: "shop", Name: "api-2", Phase: "Running", Containers: []kube.Container{{Name: "api", State: "running", Ready: true}}},
	}}
	got := logTargets(tg, "api", "", t0, testLim, t0)
	if len(got) != 1 || got[0].pod != "api-2" {
		t.Errorf("logTargets() = %+v, want current log of api-2", got)
	}
}

func TestLogTargetsNoCurrentLogWhenWaiting(t *testing.T) {
	tg := Target{Pods: []kube.Pod{{Namespace: "shop", Name: "api-1", Containers: []kube.Container{{Name: "api", State: "waiting"}}}}}
	if got := logTargets(tg, "api", "", t0, testLim, t0); len(got) != 0 {
		t.Errorf("logTargets() = %+v, want none", got)
	}
}

// TestLogTargetsTerminatedReadsCurrentRun checks that a container shown as
// terminated (Kubernetes keeps the crashed run as current during the
// back-off) has the log of that run read, not of the run before, whose log
// the kubelet may have removed already.
func TestLogTargetsTerminatedReadsCurrentRun(t *testing.T) {
	c := restarted("api")
	c.State = "terminated"
	tg := Target{Focus: "api-2", Pods: []kube.Pod{{Namespace: "shop", Name: "api-2", Containers: []kube.Container{c}}}}
	got := logTargets(tg, "api", "", t0, testLim, t0)
	want := []logTarget{{ns: "shop", pod: "api-2", container: "api", ended: true}}
	if diff := cmp.Diff(want, got, cmp.AllowUnexported(logTarget{})); diff != "" {
		t.Errorf("logTargets() mismatch (-want +got):\n%s", diff)
	}
}

// TestCollectTerminatedLogIsAnEndedRun checks that the log of a container
// shown as terminated reads the current run but is marked as an ended run:
// the card must not title the crash output as the current, live run.
func TestCollectTerminatedLogIsAnEndedRun(t *testing.T) {
	f := apiFake(0)
	c := restarted("api")
	c.State = "terminated"
	f.addPod(kube.Pod{Namespace: "shop", Name: "p", Containers: []kube.Container{c}})
	f.logs["shop/p/api"] = "panic: boom"
	r := collect(t, f, podPlan("p"))
	if v := r.Doc.Logs.Data; len(v) != 1 || !v[0].Previous || v[0].Text != "panic: boom" {
		t.Errorf("Logs = %+v, want one view of the ended run", r.Doc.Logs)
	}
	if len(f.logCalls) != 1 || f.logCalls[0].opts.Previous {
		t.Errorf("Log calls = %+v, want one read of the current run", f.logCalls)
	}
}
