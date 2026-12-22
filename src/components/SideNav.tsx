import { useState, type ReactNode } from 'react'
import {
  CaretRight,
  ComputerTower,
  Gear,
  HardDrive,
  ListChecks,
  Package,
  ShareNetwork,
  SquaresFour,
  Stack,
  Wrench,
} from '@phosphor-icons/react'
import {
  SidebarGroup,
  SidebarGroupContent,
  SidebarMenu,
  SidebarMenuButton,
  SidebarMenuItem,
  SidebarMenuSub,
  SidebarMenuSubButton,
  SidebarMenuSubItem,
  useSidebar,
} from '@/components/ui/sidebar'
import { useNavigation } from '@/hooks/useNavigation'
import { useI18n } from '@/i18n/context'
import { MENU, menuPlace, shownInMenu, type MenuGroup, type ScreenId, type Usage } from '@/lib/nav'
import { cn } from '@/lib/utils'

const ICON: Record<MenuGroup['id'], ReactNode> = {
  start: <SquaresFour />,
  machines: <ComputerTower />,
  storage: <HardDrive />,
  services: <Stack />,
  applications: <Package />,
  activity: <ListChecks />,
  network: <ShareNetwork />,
  advanced: <Wrench />,
  system: <Gear />,
}

/**
 * The side menu: nine destinations, one open at a time onto its screens.
 * Following a link opens the destination that holds it; a click on a
 * destination opens or closes it. On the icon rail a destination widens the
 * menu onto its screens; on a phone, picking a screen closes the sheet.
 */
export function SideNav({
  active,
  withFindings,
  usage,
}: {
  active: ScreenId
  withFindings: ReadonlySet<string>
  usage: Partial<Record<ScreenId, Usage>>
}) {
  const { t } = useI18n()
  const { navigate } = useNavigation()
  const { state, setOpen, isMobile, setOpenMobile } = useSidebar()
  const here = menuPlace(active)
  // A choice holds until the screen changes; then the menu follows the screen.
  const [choice, setChoice] = useState<{ group: string | null; at: ScreenId }>()
  const held = choice?.at === active ? choice : undefined
  const openGroup = held ? held.group : here.id
  const rail = state === 'collapsed' && !isMobile

  const go = (screen: ScreenId) => {
    navigate(screen)
    if (isMobile) setOpenMobile(false)
  }
  const choose = (group: string | null) => setChoice({ group, at: active })

  const leaf = (screen: ScreenId) => (
    <SidebarMenuSubItem key={screen}>
      <SidebarMenuSubButton asChild isActive={screen === active}>
        <button type="button" aria-current={screen === active ? 'page' : undefined} onClick={() => go(screen)}>
          <span>{t(`nav.${screen}.label`)}</span>
        </button>
      </SidebarMenuSubButton>
    </SidebarMenuSubItem>
  )

  return (
    <SidebarGroup>
      <SidebarGroupContent>
        <SidebarMenu>
          {MENU.map((group) => {
            const label = t(`nav.group.${group.id}`)
            const holdsActive = here.id === group.id
            if (group.items.length === 1) {
              const screen = group.items[0]
              return (
                <SidebarMenuItem key={group.id}>
                  <SidebarMenuButton
                    isActive={screen === active}
                    aria-current={screen === active ? 'page' : undefined}
                    tooltip={label}
                    onClick={() => go(screen)}
                  >
                    {ICON[group.id]}
                    <span>{label}</span>
                  </SidebarMenuButton>
                </SidebarMenuItem>
              )
            }
            const open = openGroup === group.id && !rail
            const shown =
              group.id === 'advanced' ? group.items.filter((s) => shownInMenu(s, usage, withFindings, active)) : group.items
            const unused = group.items.filter((s) => !shown.includes(s))
            return (
              <SidebarMenuItem key={group.id}>
                <SidebarMenuButton
                  isActive={holdsActive && !open}
                  aria-expanded={open}
                  tooltip={label}
                  onClick={() => {
                    if (rail) {
                      setOpen(true)
                      choose(group.id)
                    } else choose(open ? null : group.id)
                  }}
                >
                  {ICON[group.id]}
                  <span className="flex-1">{label}</span>
                  <CaretRight aria-hidden="true" className={cn('transition-transform', open && 'rotate-90')} />
                </SidebarMenuButton>
                {open && (
                  <SidebarMenuSub>
                    {shown.map(leaf)}
                    {unused.length > 0 && (
                      <li className="px-2 py-1 text-xs text-muted-foreground">
                        {t('nav.advanced.unused', { list: unused.map((s) => t(`nav.${s}.label`)).join(', ') })}
                      </li>
                    )}
                  </SidebarMenuSub>
                )}
              </SidebarMenuItem>
            )
          })}
        </SidebarMenu>
      </SidebarGroupContent>
    </SidebarGroup>
  )
}
