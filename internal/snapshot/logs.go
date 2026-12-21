// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package snapshot

import (
	"context"
	"errors"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/cicdteam/alertdesk/internal/kube"
)

const (
	defaultLogLines = 200
	defaultLogBytes = 64 << 10
	logFetchBytes   = 1 << 20          // what one Log call may transfer; the last LogBytes of it are kept
	reporterLead    = 5 * time.Minute  // the reporter's log starts this long before the alert
	currentLead     = 10 * time.Minute // the current log of a target pod starts this long before the alert
	logTimeout      = 5 * time.Second  // per Log call: a slow kubelet must not eat the snapshot deadline
)

// LogView is the log of one container.
type LogView struct {
	Pod       string `json:"pod"`
	Container string `json:"container"`
	Previous  bool   `json:"previous,omitempty"` // a run that ended, not the live one
	Text      string `json:"text"`
	Truncated bool   `json:"truncated,omitempty"` // older lines were cut to fit LogBytes
}

// escapes matches CSI sequences and OSC sequences ended by BEL or ST (ESC \).
var escapes = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]|\x1b\][^\x07\x1b]*(\x07|\x1b\\)`)

// CleanLog removes ANSI sequences and control characters other than newline
// and tab.
func CleanLog(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' || (r >= 0x20 && r != 0x7f) {
			return r
		}
		return -1
	}, escapes.ReplaceAllString(s, ""))
}

type logTarget struct {
	ns, pod, container string
	opts               kube.LogOptions
	ended              bool // the current run is the crashed one (terminated)
}

// logsPart reads the log of the last crashed run of restarted containers of
// the detail pods, the plan's container first, and the current log of the
// reporter when its container is configured. Every request carries a line and
// a byte limit and its own deadline. Logs come from kubelets, so a kubelet that is down or
// slow ends this part, not the snapshot.
func logsPart(ctx context.Context, k Kube, t Target, container, reporter string, startsAt time.Time, lim Limits, now time.Time) Part[[]LogView] {
	lines, limit := lim.LogLines, lim.LogBytes
	if lines <= 0 {
		lines = defaultLogLines
	}
	if limit <= 0 {
		limit = defaultLogBytes
	}
	ts := logTargets(t, container, reporter, startsAt, lim, now)
	if len(ts) == 0 {
		return Part[[]LogView]{Status: PartSkipped}
	}
	// The kubelet applies limitBytes after tailLines, so it cuts the newest
	// lines: it only bounds the transfer. One byte over limit makes a log
	// the kubelet cut read as truncated.
	fetch := max(limit+1, logFetchBytes)
	var out Part[[]LogView]
	for _, lt := range ts {
		lt.opts.TailLines, lt.opts.LimitBytes = lines, fetch
		raw, err := readLog(ctx, k, lt)
		if err != nil {
			stop := fatal(err) || errors.Is(err, context.DeadlineExceeded)
			if out.Status == "" || stop {
				f := partFail[[]LogView](err)
				out.Status, out.Error = f.Status, f.Error
			}
			if stop {
				break
			}
			continue
		}
		text, truncated := logTail(raw, limit)
		out.Data = append(out.Data, LogView{
			Pod: lt.pod, Container: lt.container, Previous: lt.opts.Previous || lt.ended,
			Text: CleanLog(text), Truncated: truncated,
		})
	}
	if out.Status == "" {
		out.Status = PartOK
	}
	return out
}

// logTail keeps the last limit bytes of raw, from the first line that starts
// in them (unless that is the end), and reports whether anything was cut. The
// kept text is a copy, so the fetched log is not held by the document.
func logTail(raw string, limit int64) (string, bool) {
	if int64(len(raw)) <= limit {
		return raw, false
	}
	s := raw[int64(len(raw))-limit:]
	if i := strings.IndexByte(s, '\n'); i >= 0 && i < len(s)-1 {
		s = s[i+1:]
	}
	return strings.Clone(strings.ToValidUTF8(s, "")), true
}

func readLog(ctx context.Context, k Kube, lt logTarget) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, logTimeout)
	defer cancel()
	return k.Log(ctx, lt.ns, lt.pod, lt.container, lt.opts)
}

func logTargets(t Target, container, reporter string, startsAt time.Time, lim Limits, now time.Time) []logTarget {
	var ts []logTarget
	for _, p := range detailPods(t, lim.DetailPods, now) {
		for _, c := range p.Containers {
			if c.RestartCount == 0 || c.LastTerminated == nil {
				continue
			}
			// A container shown as terminated is the crashed run itself:
			// Kubernetes keeps it as current during the back-off, and the run
			// before it may have no log left.
			ended := c.State == "terminated"
			lt := logTarget{ns: p.Namespace, pod: p.Name, container: c.Name, opts: kube.LogOptions{Previous: !ended}, ended: ended}
			if p.Name == t.Focus && c.Name == container {
				ts = slices.Insert(ts, 0, lt)
			} else {
				ts = append(ts, lt)
			}
		}
	}
	ts = ts[:min(len(ts), max(lim.DetailPods, 0))]
	if len(ts) == 0 && lim.DetailPods > 0 {
		if lt, ok := currentLogTarget(t, container, startsAt, lim, now); ok {
			ts = append(ts, lt)
		}
	}
	if r := t.Reporter; r != nil && reporter != "" && lim.ReporterLogs[reporter] {
		ts = append(ts, logTarget{ns: r.Namespace, pod: r.Name, container: reporter, opts: kube.LogOptions{Since: startsAt.Add(-reporterLead)}})
	}
	return ts
}

// currentLogTarget is the current log of one pod, for a target where no
// container restarted: the first detail pod, or the first pod of a healthy
// service. Logs are stored raw; level filtering belongs to the UI.
func currentLogTarget(t Target, container string, startsAt time.Time, lim Limits, now time.Time) (logTarget, bool) {
	// Detail pods first, then the rest; the first started pod is taken.
	pods := append(detailPods(t, lim.DetailPods, now), t.Pods...)
	// The kubelet refuses the log of a container that has not started.
	started := func(c kube.Container) bool { return c.State != "waiting" || c.RestartCount > 0 }
	for _, p := range pods {
		if p.Phase == "Pending" {
			continue
		}
		var cs []kube.Container
		for _, c := range p.Containers {
			if started(c) {
				cs = append(cs, c)
			}
		}
		if len(cs) == 0 {
			continue
		}
		name := cs[0].Name
		if slices.ContainsFunc(cs, func(c kube.Container) bool { return c.Name == container }) {
			name = container
		}
		return logTarget{ns: p.Namespace, pod: p.Name, container: name, opts: kube.LogOptions{Since: startsAt.Add(-currentLead)}}, true
	}
	return logTarget{}, false
}
