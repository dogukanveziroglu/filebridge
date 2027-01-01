import { MenuButton, type MenuItem } from '../components/Menu'
import type { IconName } from '../icons/Icon'
import { setTheme, type Theme, useTheme } from './theme'

const choices: { theme: Theme; label: string; icon: IconName }[] = [
  { theme: 'system', label: 'Colours of the system', icon: 'contrast' },
  { theme: 'light', label: 'Light colours', icon: 'sun' },
  { theme: 'dark', label: 'Dark colours', icon: 'moon' },
]

/** The choice of the colours, for a menu. */
export function useThemeItems(): MenuItem[] {
  const theme = useTheme()
  return choices.map((choice) => ({
    label: choice.label,
    checked: choice.theme === theme,
    onSelect: () => setTheme(choice.theme),
  }))
}

/** For the gallery, which has no engine and so no other settings. */
export function ThemeMenu() {
  const theme = useTheme()
  return (
    <MenuButton
      iconOnly
      variant="quiet"
      label="Colours"
      icon={choices.find((choice) => choice.theme === theme)?.icon ?? 'contrast'}
      items={useThemeItems()}
    />
  )
}
