import { MenuButton } from '../components/Menu'
import type { IconName } from '../icons/Icon'
import { setTheme, type Theme, useTheme } from './theme'

const choices: { theme: Theme; label: string; icon: IconName }[] = [
  { theme: 'system', label: 'Same as the system', icon: 'contrast' },
  { theme: 'light', label: 'Light', icon: 'sun' },
  { theme: 'dark', label: 'Dark', icon: 'moon' },
]

export function ThemeMenu() {
  const theme = useTheme()
  return (
    <MenuButton
      iconOnly
      variant="quiet"
      label="Colours"
      icon={choices.find((choice) => choice.theme === theme)?.icon ?? 'contrast'}
      items={choices.map((choice) => ({
        label: choice.label,
        checked: choice.theme === theme,
        onSelect: () => setTheme(choice.theme),
      }))}
    />
  )
}
