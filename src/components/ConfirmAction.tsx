import { useState, type ReactNode } from 'react'

import {
  AlertDialog,
  AlertDialogAction,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle,
} from '@/components/ui/alert-dialog'
import { buttonVariants } from '@/components/ui/button-variants'
import { Input } from '@/components/ui/input'
import { useI18n } from '@/i18n/context'

/**
 * The confirmation ladder. 1: disruptive but recoverable. 2: risky, red button,
 * plus the typed `proof` when given, a checkbox otherwise. 3: destroys data,
 * red button, never enabled without the typed proof. (Level 0, reversible with
 * no impact, is a plain button and needs no component.)
 */
export type ConfirmLevel = 1 | 2 | 3

interface ConfirmProps {
  level: ConfirmLevel
  title: string
  effect: ReactNode
  /** What the action touches, counted where it can be. */
  touched: ReactNode
  /** The whole "Reversible: ..." / "Irreversible: ..." sentence. */
  reversible: string
  /** The verb, never a bare "Confirm". */
  confirmLabel: string
  /** False while a fact the decision needs is loading, failed or stale. */
  ready?: boolean
  proof?: { expected: string; label: string }
  onConfirm: () => void
  children?: ReactNode
}

export function ConfirmAction({
  open,
  onClose,
  ...props
}: ConfirmProps & { open: boolean; onClose: () => void }) {
  return (
    <AlertDialog open={open} onOpenChange={(o) => !o && onClose()}>
      <AlertDialogContent>
        {/* Mounted only while open, so a typed proof or a tick never carries over. */}
        <Body {...props} />
      </AlertDialogContent>
    </AlertDialog>
  )
}

function Body({
  level,
  title,
  effect,
  touched,
  reversible,
  confirmLabel,
  ready = true,
  proof,
  onConfirm,
  children,
}: ConfirmProps) {
  const { t } = useI18n()
  const [typed, setTyped] = useState('')
  const [ticked, setTicked] = useState(false)

  const proven = proof ? proof.expected !== '' && typed.trim() === proof.expected : level === 2 && ticked
  const enabled = ready && (level === 1 || proven)

  return (
    <>
      <AlertDialogHeader>
        <AlertDialogTitle>{title}</AlertDialogTitle>
        <AlertDialogDescription asChild>
          <div className="text-xs space-y-2">
            <div>{effect}</div>
            <div>{touched}</div>
            <div className="font-medium text-foreground">{reversible}</div>
          </div>
        </AlertDialogDescription>
      </AlertDialogHeader>
      {children}
      {proof ? (
        <label className="block space-y-1 text-xs">
          <span>
            {/* The value to type is monospace, so that 0/O and 1/l can be told apart. */}
            {proof.expected
              ? proof.label.split(proof.expected).flatMap((part, i) =>
                  i ? [<span key={i} className="font-mono">{proof.expected}</span>, part] : [part])
              : proof.label}
          </span>
          <Input
            value={typed}
            onChange={(e) => setTyped(e.target.value)}
            className="font-mono text-xs"
            spellCheck={false}
            autoComplete="off"
          />
        </label>
      ) : (
        level === 2 && (
          <label className="flex items-center gap-2 text-xs">
            <input type="checkbox" checked={ticked} onChange={(e) => setTicked(e.target.checked)} />
            {t('confirm.acknowledge')}
          </label>
        )
      )}
      <AlertDialogFooter>
        <AlertDialogCancel>{t('common.cancel')}</AlertDialogCancel>
        <AlertDialogAction
          className={level >= 2 ? buttonVariants({ variant: 'destructive' }) : undefined}
          disabled={!enabled}
          onClick={onConfirm}
        >
          {confirmLabel}
        </AlertDialogAction>
      </AlertDialogFooter>
    </>
  )
}
