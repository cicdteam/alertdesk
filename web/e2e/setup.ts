// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import { request } from '@playwright/test';

import type { Alert, Dashboard } from '../src/api/types';
import { AM, API, LOGIN, PASSWORD, runAlerts, runApps } from './stack';

// The state a seed alert ends in, as alertdesk shows it.
type Final = 'firing' | 'resolved' | 'silenced' | 'inhibited';

const reached: Record<Final, (a: Alert) => boolean> = {
  firing: (a) => a.status === 'firing',
  resolved: (a) => a.status === 'resolved',
  silenced: (a) => a.status === 'firing' && a.silenced_by.length > 0,
  inhibited: (a) => a.status === 'firing' && a.inhibited_by.length > 0,
};

type Seed = {
  alertname: string;
  app: string;
  pod: string;
  severity?: string;
  final?: Final; // default firing
  startsAt?: number; // ms, default now
  endsAt?: number; // ms, where a resolved one ends, default a minute before it is resolved
  annotations?: Record<string, string>;
};

// Logs in once (the tests reuse the session, see stack.ts), seeds this run's
// alerts in every state a filter or a screen tells apart and waits until
// alertdesk has each in its final state. Every seed alert carries
// e2e_run=<run> and every spec looks only at those, so leftovers of earlier
// runs change nothing. The returned function is the global teardown.
export default async function setup(): Promise<() => Promise<void>> {
  const run = `e2e-${Date.now().toString(36)}`;
  process.env.E2E_RUN = run;
  const [a, b, c, d, e] = runApps();
  const now = Date.now();
  const at = (ms: number) => new Date(ms).toISOString();

  const crash = { summary: 'Pod is crash looping' };
  const seed: Seed[] = [
    { alertname: 'KubePodCrashLooping', app: a, pod: `${a}-1`, severity: 'critical', annotations: crash },
    { alertname: 'KubePodCrashLooping', app: a, pod: `${a}-2`, severity: 'critical', annotations: crash },
    {
      alertname: 'HighErrorRate',
      app: a,
      pod: '<img src=x onerror=alert(1)>',
      severity: 'warning',
      annotations: {
        summary: 'Error rate above 5%',
        description: '<script>alert(1)</script> see https://wiki.example.com/r',
        runbook_url: 'javascript:alert(1)',
      },
    },
    ...[1, 2, 3, 4, 5, 6, 7].map((i) => ({ alertname: 'E2EFlood', app: b, pod: `${b}-${i}`, severity: 'info' })),
    { alertname: 'E2ENoSeverity', app: b, pod: `${b}-x` },
    { alertname: 'E2EOld', app: b, pod: `${b}-old`, severity: 'warning', startsAt: now - 3 * 3_600_000 },
    // Outside the feed's shortest period. Alertmanager sends no alert that
    // it never sent firing, so this one too fires first.
    {
      alertname: 'E2EOldResolved',
      app: b,
      pod: `${b}-oldr`,
      severity: 'warning',
      final: 'resolved' as const,
      startsAt: now - 3 * 3_600_000,
      endsAt: now - 2 * 3_600_000,
    },
    // A minute apart, 12 to 10 min ago (Alertmanager wants them before
    // endsAt): the first two are the history of the last.
    ...['critical', 'warning', 'info'].map((severity, i) => ({
      alertname: 'E2EResolved',
      app: a,
      pod: `${a}-r-${severity}`,
      severity,
      final: 'resolved' as const,
      startsAt: now - (12 - i) * 60_000,
    })),
    { alertname: 'E2ESilenced', app: a, pod: `${a}-s`, severity: 'warning', final: 'silenced' },
    { alertname: 'E2EInhibitSource', app: b, pod: `${b}-src`, severity: 'critical' },
    { alertname: 'E2EInhibitTarget', app: b, pod: `${b}-tgt`, severity: 'warning', final: 'inhibited' },
    { alertname: 'E2ESingle', app: c, pod: `${c}-1`, severity: 'warning' },
    // The first firing of E2ERefire; refire below is its second.
    {
      alertname: 'E2ERefire',
      app: e,
      pod: `${e}-1`,
      severity: 'warning',
      final: 'resolved' as const,
      startsAt: now - 30 * 60_000,
      endsAt: now - 20 * 60_000,
    },
    // Long names for the phone: none may widen the page.
    ...Array.from({ length: 20 }, (_, i) => ({
      alertname: `E2EAlertNameLongEnoughToNeedAWrap${String(i + 1).padStart(2, '0')}`,
      app: d,
      pod: `${d}-${i + 1}`,
      severity: 'info',
    })),
  ];
  // Fires again with the same labels once its first firing is resolved: a
  // second row of the same fingerprint.
  const refire: Seed = {
    alertname: 'E2ERefire',
    app: e,
    pod: `${e}-1`,
    severity: 'warning',
    startsAt: now - 5 * 60_000,
  };

  // The rows as Alertmanager takes them, each ending at endsAt(row).
  const alerts = (rows: Seed[], endsAt: (s: Seed) => number) =>
    rows.map((s) => ({
      labels: {
        e2e_run: run,
        cluster: 'prod-1',
        namespace: 'shop',
        alertname: s.alertname,
        app: s.app,
        pod: s.pod,
        ...(s.severity ? { severity: s.severity } : {}),
      },
      annotations: s.annotations ?? {},
      startsAt: at(s.startsAt ?? now),
      endsAt: at(endsAt(s)),
    }));

  // Seeds only the tests' own alertdesk, never the demo's: not even a login
  // on the demo's ports (deploy/dev/compose.yaml).
  const demo = [process.env.ALERTDESK_PORT ?? '8080', process.env.ALERTDESK_B_PORT ?? '8081'];
  if (demo.includes(new URL(API).port)) throw new Error(`${API} is the demo alertdesk, not the tests' one`);

  const ctx = await request.newContext();
  try {
    const login = await ctx
      .post(`${API}/api/v1/auth/login`, { data: { login: LOGIN, password: PASSWORD }, timeout: 15_000 })
      .catch(() => null);
    if (!login) throw new Error('start the dev stack: make dev-up');
    if (login.status() !== 200) throw new Error(`login as ${LOGIN}: ${login.status()} ${await login.text()}`);
    process.env.E2E_STATE = JSON.stringify(await ctx.storageState());

    // The tests' alertdesk has cluster e2e, the demo's none.
    const dashboard = await ctx.get(`${API}/api/v1/dashboard`);
    if (!dashboard.ok()) throw new Error(`${API}/api/v1/dashboard answered ${dashboard.status()}`);
    const clusters = ((await dashboard.json()) as Dashboard).clusters.map((c) => c.name);
    if (!clusters.includes('e2e')) {
      throw new Error(`${API} shows clusters ${clusters.join(', ')}, no e2e: not the tests' alertdesk`);
    }

    // Before the alerts, so E2ESilenced is silenced from its first moment.
    const matcher = (name: string, value: string) => ({ name, value, isRegex: false, isEqual: true });
    const silence = await ctx.post(`${AM}/api/v2/silences`, {
      data: {
        matchers: [matcher('e2e_run', run), matcher('alertname', 'E2ESilenced')],
        startsAt: at(now),
        endsAt: at(now + 3_600_000),
        createdBy: 'e2e',
        comment: `Seed of ${run}`,
      },
    });
    if (!silence.ok()) throw new Error(`Alertmanager answered ${silence.status()}: ${await silence.text()}`);
    process.env.E2E_SILENCE = ((await silence.json()) as { silenceID: string }).silenceID;

    const post = async (rows: Seed[], endsAt: (s: Seed) => number) => {
      const res = await ctx.post(`${AM}/api/v2/alerts`, { data: alerts(rows, endsAt) });
      if (!res.ok()) throw new Error(`Alertmanager answered ${res.status()}: ${await res.text()}`);
    };
    // Each wait polls alertdesk until every row is in its state; all of them
    // share one deadline.
    const deadline = Date.now() + 60_000;
    const wait = async (rows: Seed[], state: (s: Seed) => Final) => {
      for (;;) {
        const got = await runAlerts(ctx);
        const done = (s: Seed) =>
          got.some((g) => g.alertname === s.alertname && g.labels.pod === s.pod && reached[state(s)](g));
        const missing = rows.filter((s) => !done(s)).map((s) => `${s.alertname} ${s.pod} ${state(s)}`);
        if (missing.length === 0) return;
        if (Date.now() > deadline) {
          throw new Error(`alertdesk did not get these alerts within 60 s: ${missing.join(', ')}`);
        }
        await new Promise((r) => setTimeout(r, 1000));
      }
    };

    // A resolved alert is one alertdesk saw firing first.
    const resolved = seed.filter((s) => s.final === 'resolved');
    await post(seed, () => now + 15 * 60_000);
    await wait(resolved, () => 'firing');
    await post(resolved, (s) => s.endsAt ?? Date.now() - 60_000);
    await wait(seed, (s) => s.final ?? 'firing');
    await post([refire], () => now + 15 * 60_000);
    await wait([refire], () => 'firing');
  } finally {
    await ctx.dispose();
  }

  // Expires the seed's silence and resolves the seed alerts that still fire,
  // refire among them, then waits until alertdesk shows none of them firing:
  // a run leaves nothing firing behind.
  return async () => {
    const ctx = await request.newContext({ storageState: JSON.parse(process.env.E2E_STATE ?? '{}') });
    try {
      const res = await ctx.delete(`${AM}/api/v2/silence/${process.env.E2E_SILENCE}`);
      if (!res.ok()) throw new Error(`expiring the seed's silence: Alertmanager answered ${res.status()}`);
      const end = Date.now();
      const resolve = await ctx.post(`${AM}/api/v2/alerts`, {
        data: alerts([...seed.filter((s) => s.final !== 'resolved'), refire], () => end),
      });
      if (!resolve.ok()) throw new Error(`resolving the seed: Alertmanager answered ${resolve.status()}`);
      // The silenced and inhibited ones were never notified, so alertdesk
      // resolves them at a poll after poll_grace (deploy/dev/alertdesk-e2e.yaml).
      const deadline = Date.now() + 90_000;
      for (;;) {
        const firing = (await runAlerts(ctx)).filter((a) => a.status === 'firing');
        if (firing.length === 0) return;
        if (Date.now() > deadline) {
          const names = firing.map((a) => `${a.alertname} ${a.labels.pod}`).join(', ');
          throw new Error(`alertdesk still shows these alerts of ${run} firing 90 s after resolving them: ${names}`);
        }
        await new Promise((r) => setTimeout(r, 1000));
      }
    } finally {
      await ctx.dispose();
    }
  };
}
