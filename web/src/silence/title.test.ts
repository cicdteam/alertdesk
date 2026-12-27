// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import i18n from 'i18next';
import { beforeEach, expect, test } from 'vitest';
import type { Matcher, Settings } from '../api/types';
import { initI18n } from '../i18n';
import { silenceTitle, titledRows } from './title';

const settings: Settings = {
  severity_order: [],
  app_labels: ['app_kubernetes_io_name', 'app', 'deployment', 'statefulset', 'exported_service'],
  reporter_containers: ['kube-state-metrics'],
};

// ms reads matchers as Alertmanager writes them: name=v, !=v, =~v, !~v.
const ms = (...texts: string[]): Matcher[] =>
  texts.map((text) => {
    const [, name = '', op = '', value = ''] = /^(\w+)(=~|!~|!=|=)(.*)$/.exec(text) ?? [];
    return { name, value, is_regex: op.endsWith('~'), is_equal: op.startsWith('=') };
  });

const silence = (matchers: Matcher[], cluster = 'prod-1') => ({ source: 'am', cluster, matchers });

const title = (own: Matcher[], pods?: Matcher[]) => {
  const { before, name, after } = silenceTitle(pods ? [silence(own), silence(pods)] : [silence(own)], settings, i18n.t);
  return before + name + after;
};

beforeEach(() => initI18n('ru'));

const pod = 'pod=~checkout-[bcdf456789]{5,10}-[bcdfghjklmnpqrstvwxz2456789]{5}';

// What else the two have is their cluster labels, whatever their name.
test.each([
  ['region=prod-1', 'Деплоймент shop/checkout и его поды'],
  ['cluster=dc-1', 'Деплоймент shop/checkout и его поды, cluster=dc-1'],
])('silenceTitle names both silences of a deployment as one, %s', (cluster, want) => {
  expect(title(ms(cluster, 'namespace=shop', 'deployment=checkout'), ms(cluster, 'namespace=shop', pod))).toBe(want);
});

// The labels of an alert made of the metrics of kube-state-metrics, as the
// preset "only this alert" takes them all.
const all = ms(
  'alertname=KubePodCrashLooping',
  'cluster=prod-1',
  'severity=warning',
  'namespace=monitoring',
  'pod=kube-state-metrics-5d9c8b7f6-x2k4p',
  'container=kube-state-metrics',
  'exported_namespace=shop',
  'exported_pod=checkout-7d9f8b6c5-abcde',
  'exported_container=api',
  'app=kube-state-metrics',
  ...Array.from({ length: 12 }, (_, i) => `extra_${i}=x`),
);

test.each([
  // The alert, then the object when an equality names it.
  ['Alert', ms('alertname=HighErrorRate', 'namespace=shop', 'app=api'), 'HighErrorRate у shop/api'],
  ['Alert of a pod', ms('alertname=OOM', 'namespace=shop', 'app=api', 'pod=api-0'), 'OOM у пода shop/api-0'],
  ['Alert of a deployment', ms('alertname=Down', 'namespace=shop', 'deployment=api'), 'Down у деплоймента shop/api'],
  ['Alert of a workload', ms('alertname=Down', 'namespace=shop', 'statefulset=db'), 'Down у StatefulSet shop/db'],
  ['Alert of a node', ms('alertname=KubeNodeNotReady', 'node=worker-7', 'namespace=monitoring'), 'KubeNodeNotReady на ноде worker-7'],
  ['Alert in a namespace', ms('alertname=CdnMetricMissing', 'namespace=cdn', 'severity=warning'), 'CdnMetricMissing в cdn'],
  ['Alert of the node of an exporter', ms('alertname=A', 'node=infra-1', 'exported_node=worker-5'), 'A на ноде worker-5'],
  ['Alert everywhere', ms('alertname=TargetDown', 'job=node-exporter'), 'TargetDown'],
  ['22 labels', all, 'KubePodCrashLooping у пода shop/checkout-7d9f8b6c5-abcde'],
  // Without the alert the object is all that is silenced.
  ['Namespace', ms('cluster=prod-1', 'namespace=shop'), 'Namespace shop'],
  ['App', ms('namespace=shop', 'app_kubernetes_io_name=api'), 'Приложение shop/api'],
  ['App without a namespace', ms('app=api', 'namespace='), 'Приложение api, namespace='],
  ['Pod', ms('namespace=shop', 'pod=api-0'), 'Под shop/api-0'],
  ['Deployment without its pods', ms('namespace=shop', 'deployment=checkout'), 'Деплоймент shop/checkout'],
  ['Workload', ms('namespace=shop', 'daemonset=agent'), 'DaemonSet shop/agent'],
  // Then every other condition limits it, so the title goes on with it.
  ['More conditions', ms('severity=info', 'namespace=web', 'namespace=shop', 'app=api', 'cluster!=prod-1'), 'Приложение shop/api, severity=info, namespace=web, cluster!=prod-1'],
  ['Node', ms('node=worker-7', 'exported_node=vm-1', 'namespace=shop'), 'Нода worker-7, exported_node=vm-1, namespace=shop'],
  ['Cluster of another name', ms('cluster=dc-1', 'namespace=shop'), 'Namespace shop, cluster=dc-1'],
  ['Value of the cluster', ms('namespace=shop', 'team=prod-1'), 'Namespace shop, team=prod-1'],
  // What the exporter reports: its own namespace, pod and app are not it.
  ['exported_namespace', ms('alertname=A', 'namespace=monitoring', 'app=exporter', 'exported_namespace=shop'), 'A в shop'],
  ['exported_deployment', ms('exported_namespace=shop', 'exported_deployment=api', 'namespace=monitoring'), 'Деплоймент shop/api, namespace=monitoring'],
  ['exporter', ms('alertname=A', 'namespace=shop', 'pod=ksm-0', 'container=kube-state-metrics'), 'A в shop'],
  // A regex or a negation stays as it is written.
  ['Regex on alertname', ms('alertname=~Kube.*', 'namespace=shop'), 'Namespace shop, alertname=~Kube.*'],
  ['Negated alertname', ms('alertname!=Watchdog', 'node=worker-7'), 'Нода worker-7, alertname!=Watchdog'],
  ['Regex and no name', ms('cluster=prod-1', 'alertname=~Kube.*'), 'cluster=prod-1, alertname=~Kube.*'],
  ['Negated namespace', ms('alertname=OOM', 'namespace!=kube-system'), 'OOM, namespace!=kube-system'],
  ['Regex on the app', ms('alertname=OOM', 'namespace=shop', 'app!~api|web'), 'OOM в shop, app!~api|web'],
  ['Regex on a workload', ms('alertname=KubeJobFailed', 'job_name=~backup-.*'), 'KubeJobFailed, job_name=~backup-.*'],
  ['Regex on an exported label', ms('alertname=A', 'exported_pod=~api-.*'), 'A, exported_pod=~api-.*'],
  ['Regex on an exported app', ms('alertname=A', 'exported_service=~api-.*'), 'A, exported_service=~api-.*'],
  ['No value', ms('alertname=A', 'namespace='), 'A, namespace='],
  // Next to an alert the title tells of no other label, whatever its operator:
  // the count of the conditions says that there are more.
  ['Regex on another label', ms('alertname=A', 'severity=~warning|info'), 'A'],
])('silenceTitle: %s', (_, matchers, want) => {
  expect(title(matchers)).toBe(want);
});

// Two silences of one alert of a GitOps tool, as "only this alert" makes them:
// 18 conditions of 22 are the same.
const syncFailed = (n: number, name: string) =>
  silence(
    ms(
      'alertname=SyncFailed',
      'exported_namespace=shop',
      `dest_server=https://k8s-${n}.example.com:6443`,
      `instance=10.0.0.${n}:8082`,
      `name=${name}`,
      `pod=gitops-${n}`,
      ...Array.from({ length: 16 }, (_, i) => `same_${i}=x`),
    ),
  );

const a = (...texts: string[]) => silence(ms('alertname=A', ...texts));

test.each([
  [
    'the label that is not of the scrape and the shortest',
    [syncFailed(1, 'checkout-api'), syncFailed(2, 'checkout-web')],
    ['SyncFailed в shop, name=checkout-api', 'SyncFailed в shop, name=checkout-web'],
  ],
  [
    'a condition that one of them lacks, of two as long the first by name',
    [a('team=checkout', 'severity=info'), a()],
    ['A, severity=info', 'A'],
  ],
  [
    'all that differs when no label is enough',
    [a('job=x', 'severity=info', 'team=web'), a('job=x', 'team=api', 'severity=info'), a('job=x', 'team=api')],
    ['A, severity=info, team=web', 'A, severity=info, team=api', 'A, team=api'],
  ],
  [
    'a label though one of them is there twice',
    [a('job=x', 'name=checkout'), a('job=x', 'name=checkout'), a('job=y', 'name=api')],
    ['A, name=checkout', 'A, name=checkout', 'A, name=api'],
  ],
  ['nothing when nothing differs', [a('team!=web', 'team!=api'), a('team!=api', 'team!=web')], ['A', 'A']],
  ['nothing in two clusters', [a('team=web'), silence(ms('alertname=A', 'team=api'), 'prod-2')], ['A', 'A']],
])('titledRows tells equal titles apart by %s', (_, silences, want) => {
  const rows = titledRows(silences.map((s) => [s]), settings, i18n.t);
  expect(rows.map(({ title: { before, name, after } }) => before + name + after)).toEqual(want);
});

test('silenceTitle in English', async () => {
  await initI18n('en');
  expect(title(ms('namespace=shop', 'deployment=checkout'), ms('namespace=shop', pod))).toBe(
    'Deployment shop/checkout and its pods',
  );
  expect(title(ms('alertname=HighErrorRate', 'namespace=shop', 'app=api'))).toBe('HighErrorRate for shop/api');
  expect(title(ms('alertname=Down', 'namespace=shop', 'statefulset=db'))).toBe('Down for StatefulSet shop/db');
  expect(title(ms('alertname=KubeNodeNotReady', 'node=worker-7'))).toBe('KubeNodeNotReady on node worker-7');
  expect(title(ms('alertname=CdnMetricMissing', 'namespace=cdn'))).toBe('CdnMetricMissing in cdn');
});

// Only what an equality names is set apart as a name.
test('silenceTitle sets the name apart from the words', () => {
  expect(silenceTitle([silence(ms('alertname=OOM', 'node=worker-7'))], settings, i18n.t)).toEqual({
    before: '',
    name: 'OOM',
    after: ' на ноде worker-7',
  });
  expect(silenceTitle([silence(ms('namespace=shop', 'app=api'))], settings, i18n.t)).toEqual({
    before: 'Приложение ',
    name: 'shop/api',
    after: '',
  });
});
