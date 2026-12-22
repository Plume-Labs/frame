import { useState, type ReactNode } from 'react'
import {
  CaretRight,
  ComputerTower,
  Gear,
  HardDrive,
  ListChecks,
  Package,
  SquaresFour,
  Stack,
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
  system: <Gear />,
}

/**
 * The side menu: seven destinations, one open at a time onto its screens.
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
  const [choice, setChoice] = useState<{ group: string | null; advanced: boolean; at: ScreenId }>()
  const held = choice?.at === active ? choice : undefined
  const openGroup = held ? held.group : here.group.id
  const advancedOpen = held ? held.advanced : here.advanced
  const rail = state === 'collapsed' && !isMobile

  const go = (screen: ScreenId) => {
    navigate(screen)
    if (isMobile) setOpenMobile(false)
  }
  const choose = (group: string | null, advanced = advancedOpen) => setChoice({ group, advanced, at: active })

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
            const holdsActive = here.group.id === group.id
            if (group.items.length === 1 && !group.advanced) {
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
            const advanced = (group.advanced ?? []).filter((s) => shownInMenu(s, usage, withFindings, active))
            const unused = (group.advanced ?? []).filter((s) => !advanced.includes(s))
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
                    {group.items.map(leaf)}
                    {group.advanced && (
                      <SidebarMenuSubItem>
                        <SidebarMenuSubButton asChild>
                          <button type="button" aria-expanded={advancedOpen} onClick={() => choose(group.id, !advancedOpen)}>
                            <span className="flex-1">{t('nav.group.advanced')}</span>
                            <CaretRight aria-hidden="true" className={cn('transition-transform', advancedOpen && 'rotate-90')} />
                          </button>
                        </SidebarMenuSubButton>
                        {advancedOpen && (
                          <SidebarMenuSub className="mx-2">
                            {advanced.map(leaf)}
                            {unused.length > 0 && (
                              <li className="px-2 py-1 text-xs text-muted-foreground">
                                {t('nav.advanced.unused', { list: unused.map((s) => t(`nav.${s}.label`)).join(', ') })}
                              </li>
                            )}
                          </SidebarMenuSub>
                        )}
                      </SidebarMenuSubItem>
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
