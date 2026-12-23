// node-exporter samples of every node, in one shape whether Prometheus or the
// exporter's own text gave them. Pure: the SDK reads, the screens judge.

import type { PromSample } from './ceph-diagnostic'

const LINE = /^([a-zA-Z_:][\w:]*)(?:\{([^}]*)\})?\s+(\S+)/gm
const LABEL = /(\w+)="((?:[^"\\]|\\.)*)"/g

/** The samples of a Prometheus text exposition, each with its `__name__`. Comments are skipped. */
export function parseExposition(text: string): PromSample[] {
  return [...text.matchAll(LINE)].map(([, name, labels = '', value]) => ({
    labels: { ...Object.fromEntries([...labels.matchAll(LABEL)].map((l) => [l[1], l[2]])), __name__: name },
    value: Number(value),
  }))
}

/**
 * Prometheus series by node. `uname` is `node_uname_info`, the only series
 * that names its node (`nodename`): the others are matched to it by
 * `instance`, since a node-exporter target may carry no `node` label. Every
 * node `uname` names is a key, with no sample where nothing else matched.
 */
export function samplesByNode(series: readonly PromSample[], uname: readonly PromSample[]): Map<string, PromSample[]> {
  const nodeOf = new Map(uname.filter((u) => u.labels.nodename).map((u) => [u.labels.instance ?? '', u.labels.nodename]))
  const out = new Map([...nodeOf.values()].map((n): [string, PromSample[]] => [n, []]))
  for (const s of series) {
    const node = nodeOf.get(s.labels.instance ?? '')
    if (node) out.get(node)!.push(s)
  }
  return out
}

/** The first sample named `name` whose labels include `labels`; undefined when there is none. */
export function valueOf(samples: readonly PromSample[], name: string, labels: Record<string, string> = {}): number | undefined {
  return samples.find((s) => s.labels.__name__ === name && Object.entries(labels).every(([k, v]) => s.labels[k] === v))?.value
}
