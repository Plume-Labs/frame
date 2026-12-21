import { useMemo, useState } from 'react'
import { toast } from 'sonner'

import { Button } from '@/components/ui/button'
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from '@/components/ui/dialog'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { createFrameClient } from '@/lib/frame-sdk'
import {
  CONFIRM_SERIAL_HINT,
  CONFIRM_SERIAL_LABEL,
  confirmationMatches,
  installBlockers,
  installLinks,
  machineOptionLabel,
  parseMACs,
  type InstallCreateSpec,
} from '@/lib/installs'
import type { Machine } from '@/lib/machines'
import { useI18n } from '@/i18n/context'

const frame = createFrameClient()

type LayoutKind = 'single-disk' | 'mirror'
type ClusterMode = 'init' | 'join'
type BootMode = 'UEFI' | 'Legacy'

interface DiskField {
  byID: string
  sizeBytes: string
}

const EMPTY_DISK: DiskField = { byID: '', sizeBytes: '' }

function diskCountFor(kind: LayoutKind): number {
  return kind === 'mirror' ? 2 : 1
}

/**
 * Starts a `FrameInstall`: picks the machine, names the node, chooses the
 * disk layout and cluster role, and requires the machine's own serial typed
 * back before the button unlocks.
 *
 * Only an inventoried `FrameMachine` is offered — one the operator has
 * already registered and the controller has successfully probed over
 * Redfish — because `confirmationMatches` needs a real serial to check
 * against, and a machine nobody has ever read a serial from cannot be
 * confirmed at all.
 *
 * **The serial is never displayed.** It is compared against, and that is
 * all. This dialog used to print it in the picker's label and again beside
 * the confirmation box, which made layer 2 of the destructive guard (design
 * §8) a typing exercise: the one control that answers *which machine* had
 * its answer sitting beside the box asking for it, so pointing at the wrong
 * machine still confirmed cleanly. (`InventoryTab` still shows serials, two
 * clicks away — the improvement is that confirming now takes a deliberate
 * second act, not that the number is unobtainable.) Every machine-derived string this dialog renders comes from
 * `installs.ts` (`machineOptionLabel`, `CONFIRM_SERIAL_LABEL`,
 * `CONFIRM_SERIAL_HINT`), which is where vitest can assert that none of
 * them carries it.
 *
 * Disk `byID` fields are free text, not read off the machine's inventory:
 * `FrameMachine.status.inventory.drives[].name` is a Redfish drive name
 * (physical drives sit under HPE's OEM SmartStorage tree, which nothing in
 * this codebase walks — `internal/redfish` leaves `Drives` nil), and
 * `InstallDisk.byID` is CEL-forced to a `/dev/disk/by-id/...` path. The two
 * are different namespaces a BMC has no way to reconcile (see
 * `frameinstall_controller.go`'s comment on the removed `checkDisksKnown`
 * guard) — an operator reads the real by-id name from the machine itself
 * (`lsblk -d -o NAME,SIZE,MODEL,WWN`, on a rescue boot or a prior OS), the
 * same way the deployment runbook does.
 */
export function InstallDialog({
  open,
  onOpenChange,
  machines,
  onCreated,
  stale,
}: {
  open: boolean
  onOpenChange: (open: boolean) => void
  machines: Machine[]
  onCreated: () => void
  /** The machines or installs could not be refreshed: erasing waits. */
  stale?: boolean
}) {
  const { t, tm } = useI18n()
  const inventoried = useMemo(() => machines.filter((m) => m.inventory !== null), [machines])

  const [machineName, setMachineName] = useState('')
  const [hostname, setHostname] = useState('')
  const [address, setAddress] = useState('')
  const [gateway, setGateway] = useState('')
  const [dns, setDns] = useState('')
  const [bondPorts, setBondPorts] = useState('')
  const [vlanID, setVlanID] = useState('')
  const [vlanPort, setVlanPort] = useState('')
  const [layoutKind, setLayoutKind] = useState<LayoutKind>('single-disk')
  const [disks, setDisks] = useState<DiskField[]>([EMPTY_DISK])
  const [clusterMode, setClusterMode] = useState<ClusterMode>('init')
  const [serverURL, setServerURL] = useState('')
  const [joinTokenRef, setJoinTokenRef] = useState('')
  const [k3sVersion, setK3sVersion] = useState('')
  const [sshKeyRef, setSshKeyRef] = useState('')
  const [bootMode, setBootMode] = useState<BootMode>('UEFI')
  const [confirmSerial, setConfirmSerial] = useState('')
  const [busy, setBusy] = useState(false)

  // A dialog reopened for a second install must not carry the first one's
  // half-typed confirmation forward — that is exactly the state in which
  // "type the serial to confirm" stops meaning anything. Done in the render
  // that sees `open` turn true, so the first frame of the dialog is already clean.
  const [wasOpen, setWasOpen] = useState(open)
  if (open !== wasOpen) {
    setWasOpen(open)
    if (open) {
      setMachineName('')
      setHostname('')
      setAddress('')
      setGateway('')
      setDns('')
      setBondPorts('')
      setVlanID('')
      setVlanPort('')
      setLayoutKind('single-disk')
      setDisks([EMPTY_DISK])
      setClusterMode('init')
      setServerURL('')
      setJoinTokenRef('')
      setK3sVersion('')
      setSshKeyRef('')
      setBootMode('UEFI')
      setConfirmSerial('')
    }
  }

  const selectedMachine = inventoried.find((m) => m.name === machineName)
  const serial = selectedMachine?.inventory?.serialNumber ?? ''

  const setLayout = (kind: LayoutKind) => {
    setLayoutKind(kind)
    setDisks((prev) => {
      const n = diskCountFor(kind)
      if (prev.length === n) return prev
      return Array.from({ length: n }, (_, i) => prev[i] ?? EMPTY_DISK)
    })
  }

  const updateDisk = (i: number, field: keyof DiskField, value: string) => {
    setDisks((prev) => prev.map((d, idx) => (idx === i ? { ...d, [field]: value } : d)))
  }

  const parsedDisks = disks.map((d) => ({
    byID: d.byID.trim(),
    sizeBytes: Number(d.sizeBytes),
  }))
  const disksValid =
    parsedDisks.length === diskCountFor(layoutKind) &&
    parsedDisks.every((d) => d.byID.startsWith('/dev/disk/by-id/') && Number.isFinite(d.sizeBytes) && d.sizeBytes > 0)

  // Split on whitespace or commas so "1.1.1.1, 8.8.8.8" and "1.1.1.1 8.8.8.8"
  // both work; the CRD caps the list at 3 and requires at least 1.
  const parsedDNS = dns.split(/[\s,]+/).filter((d) => d !== '')
  // At least one resolver, always. With none the installer halts at critical
  // priority asking for a mirror it cannot resolve — after partman has
  // already wiped every named disk, and with nothing visible to Frame but
  // the sixty-minute Installing timeout.
  const dnsValid = parsedDNS.length >= 1 && parsedDNS.length <= 3

  const links = installLinks(bondPorts, vlanID, vlanPort)

  const joinValid = clusterMode === 'init' || (serverURL.trim() !== '' && joinTokenRef.trim() !== '')

  const blockers = installBlockers({
    machineSelected: !!selectedMachine,
    hostname,
    address,
    gateway,
    dnsValid,
    linksError: links.error,
    sshKeyRef,
    k3sVersion,
    disksValid,
    joinValid,
    serialMatches: confirmationMatches(confirmSerial, serial),
    serialKnown: serial !== '',
  })
  const canSubmit = blockers.length === 0 && !busy && !stale

  async function handleCreate() {
    if (!selectedMachine || !canSubmit) return
    setBusy(true)
    try {
      const spec: InstallCreateSpec = {
        machineRef: selectedMachine.name,
        confirmSerial: confirmSerial.trim(),
        hostname: hostname.trim(),
        network: {
          address: address.trim(),
          gateway: gateway.trim(),
          dns: parsedDNS,
          ...(links.bond ? { bond: links.bond } : {}),
          ...(links.vlan ? { vlan: links.vlan } : {}),
        },
        layout: { kind: layoutKind, disks: parsedDisks },
        cluster:
          clusterMode === 'init'
            ? { mode: 'init', k3sVersion: k3sVersion.trim() }
            : {
                mode: 'join',
                serverURL: serverURL.trim(),
                joinTokenRef: joinTokenRef.trim(),
                k3sVersion: k3sVersion.trim(),
              },
        bootMode,
        sshKeyRef: sshKeyRef.trim(),
      }
      const created = await frame.installs.create(hostname.trim(), spec)
      toast.success(t('inst.created', { name: created, machine: selectedMachine.name }))
      onOpenChange(false)
      onCreated()
    } catch (e) {
      toast.error(t('inst.createFailed'), {
        description: e instanceof Error ? e.message : String(e),
      })
    } finally {
      setBusy(false)
    }
  }

  return (
    <Dialog open={open} onOpenChange={(o) => !busy && onOpenChange(o)}>
      <DialogContent className="sm:max-w-lg max-h-[85vh] overflow-y-auto">
        <DialogHeader>
          <DialogTitle className="font-mono">{t('inst.dlg.title')}</DialogTitle>
          <DialogDescription>
            {t('inst.dlg.desc')}
          </DialogDescription>
        </DialogHeader>

        <div className="space-y-4">
          <div className="space-y-1.5">
            <Label htmlFor="install-machine">{t('inst.machine')}</Label>
            <Select value={machineName} onValueChange={setMachineName}>
              <SelectTrigger id="install-machine">
                <SelectValue placeholder={t('inst.machinePlaceholder')} />
              </SelectTrigger>
              <SelectContent>
                {inventoried.map((m) => (
                  <SelectItem key={m.name} value={m.name}>
                    {machineOptionLabel({
                      name: m.name,
                      model: m.inventory?.model ?? '',
                      serialNumber: m.inventory?.serialNumber ?? '',
                    })}
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>
            {inventoried.length === 0 && (
              <p className="text-[10px] text-muted-foreground">
                {t('inst.noMachines')}
              </p>
            )}
          </div>

          <div className="grid grid-cols-2 gap-3">
            <div className="space-y-1.5">
              <Label htmlFor="install-hostname">{t('inst.hostname')}</Label>
              <Input id="install-hostname" value={hostname} onChange={(e) => setHostname(e.target.value)} placeholder="w3" />
            </div>
            <div className="space-y-1.5">
              <Label htmlFor="install-ssh-key-ref">{t('inst.sshKey')}</Label>
              <Input
                id="install-ssh-key-ref"
                value={sshKeyRef}
                onChange={(e) => setSshKeyRef(e.target.value)}
                placeholder="frame-install-ssh"
              />
            </div>
          </div>

          <div className="grid grid-cols-2 gap-3">
            <div className="space-y-1.5">
              <Label htmlFor="install-address">{t('inst.address')}</Label>
              <Input
                id="install-address"
                value={address}
                onChange={(e) => setAddress(e.target.value)}
                placeholder="192.0.2.213/24"
              />
            </div>
            <div className="space-y-1.5">
              <Label htmlFor="install-gateway">{t('inst.gateway')}</Label>
              <Input id="install-gateway" value={gateway} onChange={(e) => setGateway(e.target.value)} placeholder="192.0.2.1" />
            </div>
          </div>

          <div className="space-y-1.5">
            <Label htmlFor="install-dns">{t('inst.dns')}</Label>
            <Input
              id="install-dns"
              value={dns}
              onChange={(e) => setDns(e.target.value)}
              placeholder="192.0.2.1, 9.9.9.9"
              className="font-mono text-xs"
            />
            <p className="text-[10px] text-muted-foreground">
              {t('inst.dnsHint')}
            </p>
          </div>

          <div className="grid grid-cols-1 gap-3 sm:grid-cols-3">
            <div className="space-y-1.5 sm:col-span-3">
              <Label htmlFor="install-bond">{t('inst.bond')}</Label>
              <Input
                id="install-bond"
                value={bondPorts}
                onChange={(e) => {
                  setBondPorts(e.target.value)
                  // The VLAN port field greys out under a bond; a value typed
                  // there first would block the dialog from a field the user
                  // can no longer edit.
                  if (parseMACs(e.target.value).length > 0) setVlanPort('')
                }}
                placeholder="aa:bb:cc:00:00:01, aa:bb:cc:00:00:02"
                className="font-mono text-xs"
              />
            </div>
            <div className="space-y-1.5">
              <Label htmlFor="install-vlan">{t('inst.vlan')}</Label>
              <Input id="install-vlan" value={vlanID} onChange={(e) => setVlanID(e.target.value)} placeholder="20" inputMode="numeric" />
            </div>
            <div className="space-y-1.5 sm:col-span-2">
              <Label htmlFor="install-vlan-port">{t('inst.vlanPort')}</Label>
              <Input
                id="install-vlan-port"
                value={vlanPort}
                onChange={(e) => setVlanPort(e.target.value)}
                placeholder="aa:bb:cc:00:00:01"
                className="font-mono text-xs"
                disabled={parseMACs(bondPorts).length > 0}
              />
            </div>
            <p className="text-[10px] text-muted-foreground sm:col-span-3">
              {links.error ? tm(links.error) : t('inst.linksHint')}
            </p>
          </div>

          <div className="space-y-1.5">
            <Label htmlFor="install-layout">{t('inst.layout')}</Label>
            <Select value={layoutKind} onValueChange={(v) => setLayout(v as LayoutKind)}>
              <SelectTrigger id="install-layout">
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                <SelectItem value="single-disk">{t('inst.layout.single')}</SelectItem>
                <SelectItem value="mirror">{t('inst.layout.mirror')}</SelectItem>
              </SelectContent>
            </Select>
          </div>

          {disks.map((d, i) => (
            <div key={i} className="grid grid-cols-2 gap-3">
              <div className="space-y-1.5">
                <Label htmlFor={`install-disk-${i}-byid`}>
                  {t('inst.disk', { n: i + 1 })}
                </Label>
                <Input
                  id={`install-disk-${i}-byid`}
                  value={d.byID}
                  onChange={(e) => updateDisk(i, 'byID', e.target.value)}
                  placeholder="/dev/disk/by-id/scsi-3600..."
                  className="font-mono text-xs"
                />
              </div>
              <div className="space-y-1.5">
                <Label htmlFor={`install-disk-${i}-size`}>{t('inst.size')}</Label>
                <Input
                  id={`install-disk-${i}-size`}
                  type="number"
                  value={d.sizeBytes}
                  onChange={(e) => updateDisk(i, 'sizeBytes', e.target.value)}
                  placeholder="300000000000"
                />
              </div>
            </div>
          ))}

          <div className="space-y-1.5">
            <Label htmlFor="install-cluster">{t('inst.cluster')}</Label>
            <Select value={clusterMode} onValueChange={(v) => setClusterMode(v as ClusterMode)}>
              <SelectTrigger id="install-cluster">
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                <SelectItem value="init">{t('inst.cluster.init')}</SelectItem>
                <SelectItem value="join">{t('inst.cluster.join')}</SelectItem>
              </SelectContent>
            </Select>
          </div>

          {clusterMode === 'join' && (
            <div className="grid grid-cols-2 gap-3">
              <div className="space-y-1.5">
                <Label htmlFor="install-server-url">{t('inst.serverUrl')}</Label>
                <Input
                  id="install-server-url"
                  value={serverURL}
                  onChange={(e) => setServerURL(e.target.value)}
                  placeholder="https://192.0.2.201:6443"
                />
              </div>
              <div className="space-y-1.5">
                <Label htmlFor="install-join-token-ref">{t('inst.joinToken')}</Label>
                <Input
                  id="install-join-token-ref"
                  value={joinTokenRef}
                  onChange={(e) => setJoinTokenRef(e.target.value)}
                  placeholder="frame-k3s-join-token"
                />
              </div>
            </div>
          )}

          <div className="space-y-1.5">
            <Label htmlFor="install-k3s-version">{t('inst.k3s')}</Label>
            <Input
              id="install-k3s-version"
              value={k3sVersion}
              onChange={(e) => setK3sVersion(e.target.value)}
              placeholder="v1.33.4+k3s1"
              className="font-mono text-xs"
            />
          </div>

          <div className="space-y-1.5">
            <Label htmlFor="install-boot-mode">{t('inst.boot')}</Label>
            <Select value={bootMode} onValueChange={(v) => setBootMode(v as BootMode)}>
              <SelectTrigger id="install-boot-mode">
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                <SelectItem value="UEFI">UEFI</SelectItem>
                <SelectItem value="Legacy">{t('inst.boot.legacy')}</SelectItem>
              </SelectContent>
            </Select>
            <p className="text-[10px] text-muted-foreground">
              {t('inst.bootHint')}
            </p>
          </div>

          <div className="space-y-1.5 pt-2 border-t border-border">
            <Label htmlFor="install-confirm-serial">{t(CONFIRM_SERIAL_LABEL)}</Label>
            <Input
              id="install-confirm-serial"
              value={confirmSerial}
              onChange={(e) => setConfirmSerial(e.target.value)}
              disabled={!selectedMachine}
              className="font-mono text-xs"
              autoComplete="off"
            />
            <p className="text-[10px] text-muted-foreground">{t(CONFIRM_SERIAL_HINT)}</p>
          </div>
        </div>

        {blockers.length > 0 && (
          <p id="install-blockers" role="status" className="text-xs text-muted-foreground font-mono">
            {t('inst.stillNeeded', { list: blockers.map(tm).join(' · ') })}
          </p>
        )}

        <DialogFooter>
          <Button variant="outline" className="font-mono" onClick={() => onOpenChange(false)} disabled={busy}>
            {t('common.cancel')}
          </Button>
          <Button
            variant="destructive"
            className="font-mono"
            disabled={!canSubmit}
            aria-describedby={blockers.length > 0 ? 'install-blockers' : undefined}
            onClick={() => void handleCreate()}
          >
            {busy ? t('inst.creating') : t('inst.erase')}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
