import { CheckCircle, Circle, HandPalm, MinusCircle, PauseCircle, Spinner, WarningCircle, XCircle } from '@phosphor-icons/react'
import { useI18n } from '@/i18n/context'
import { stepStates, type Operation, type StepState } from '@/lib/operations'
import { cn } from '@/lib/utils'

const ICONS: Record<StepState, [typeof Circle, string]> = {
  done: [CheckCircle, 'text-accent'],
  current: [Spinner, 'text-primary animate-spin motion-reduce:animate-none'],
  waiting: [HandPalm, 'text-warning'],
  paused: [PauseCircle, 'text-destructive'],
  failed: [XCircle, 'text-destructive'],
  stopped: [WarningCircle, 'text-muted-foreground'],
  skipped: [MinusCircle, 'text-muted-foreground'],
  pending: [Circle, 'text-muted-foreground'],
}

/** The steps of one operation. The layout is the caller's: a wrapping row unless `className` says otherwise. */
export function OperationStepper({ operation, className }: { operation: Operation; className?: string }) {
  const { t } = useI18n()
  const states = stepStates(operation)
  return (
    <ol className={cn('flex flex-wrap gap-x-4 gap-y-1 text-xs', className)}>
      {operation.steps.map((s, i) => {
        const [Icon, tone] = ICONS[states[i]]
        return (
          <li
            key={s.label}
            aria-current={['current', 'waiting', 'paused'].includes(states[i]) ? 'step' : undefined}
            className={cn('flex items-center gap-1.5', ['pending', 'skipped'].includes(states[i]) && 'text-muted-foreground', s.human && 'font-semibold')}
          >
            <Icon
              size={16}
              weight={states[i] === 'current' || states[i] === 'pending' ? 'regular' : 'fill'}
              className={`shrink-0 ${tone}`}
              aria-label={t(`op.state.${states[i]}`)}
            />
            <span>{t(s.label, s.vars)}</span>
          </li>
        )
      })}
    </ol>
  )
}
