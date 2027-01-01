// Drawn for this project on a grid of 16, as lines of 1.5 in the colour of the text.
const circle = 'M8 14A6 6 0 1 0 8 2a6 6 0 0 0 0 12z'
const eye = 'M1.5 8S4 3.5 8 3.5 14.5 8 14.5 8 12 12.5 8 12.5 1.5 8 1.5 8z M8 9.75a1.75 1.75 0 1 0 0-3.5 1.75 1.75 0 0 0 0 3.5z'

const shapes = {
  file: 'M3.75 1.75h5.5l3 3v9.5h-8.5z M9 1.75V5h3.25',
  folder: 'M1.75 12.75v-9.5h4.5l1.5 1.75h6.5v7.75z',
  link: 'M6.75 9.25a2.75 2.75 0 0 0 4.1.25l2-2a2.75 2.75 0 0 0-3.9-3.9L7.8 4.75 M9.25 6.75a2.75 2.75 0 0 0-4.1-.25l-2 2a2.75 2.75 0 0 0 3.9 3.9L8.2 11.25',
  special: 'M5.5 2v3.5 M10.5 2v3.5 M3.75 5.5h8.5V8a4.25 4.25 0 0 1-8.5 0z M8 12.25V14.5',
  foreign: 'M3.75 1.75h5.5l3 3v9.5h-8.5z M6.25 7.5l3.5 3.5 M9.75 7.5l-3.5 3.5',
  transfers: 'M5 13V3 M2 6l3-3 3 3 M11 3v10 M8 10l3 3 3-3',
  server: 'M2.25 2.75h11.5v4.5H2.25z M2.25 8.75h11.5v4.5H2.25z M4.75 5h.01 M4.75 11h.01',
  computer: 'M2.25 2.75h11.5v8H2.25z M5.5 13.5h5 M8 10.75v2.75',
  panes: 'M2.25 2.75h11.5v10.5H2.25z M8 2.75v10.5',

  plus: 'M8 3v10 M3 8h10',
  refresh: 'M13.25 8A5.25 5.25 0 1 1 11.7 4.29 M13.25 1.75V5H10',
  search: 'M7 11.75a4.75 4.75 0 1 0 0-9.5 4.75 4.75 0 0 0 0 9.5z M10.5 10.5L14 14',
  close: 'M3.75 3.75l8.5 8.5 M12.25 3.75l-8.5 8.5',
  more: 'M3 8a.5.5 0 1 0 1 0 .5.5 0 1 0-1 0 M7.5 8a.5.5 0 1 0 1 0 .5.5 0 1 0-1 0 M12 8a.5.5 0 1 0 1 0 .5.5 0 1 0-1 0',
  copy: 'M5.75 5.75h7.5v7.5h-7.5z M10.25 5.5V2.75h-7.5v7.5H5.5',
  edit: 'M2.5 13.5l.75-3L11 2.75 13.25 5 5.5 12.75z',
  trash: 'M2.5 4.25h11 M6 4.25V2.5h4v1.75 M4 4.25l.6 9.25h6.8l.6-9.25 M6.75 7v4 M9.25 7v4',
  putBack: 'M5.5 2.75L2.25 6l3.25 3.25 M2.25 6h7.5a3.75 3.75 0 0 1 0 7.5H6',
  newFolder: 'M1.75 12.75v-9.5h4.5l1.5 1.75h6.5v7.75z M8 6.9v4 M6 8.9h4',
  newFile: 'M3.75 1.75h5.5l3 3v9.5h-8.5z M9 1.75V5h3.25 M8 7.4v4 M6 9.4h4',
  upload: 'M8 10.5V2.75 M4.75 5.75L8 2.5l3.25 3.25 M2.5 10v3.25h11V10',
  cut: 'M4.5 6.25a2 2 0 1 0 0-4 2 2 0 0 0 0 4z M4.5 13.75a2 2 0 1 0 0-4 2 2 0 0 0 0 4z M6 5.6L13.5 12.5 M6 10.4L13.5 3.5',
  moveTo: 'M1.75 12.75v-9.5h4.5l1.5 1.75h6.5v7.75z M5.5 8.9h5 M8.5 6.9l2 2-2 2',
  pause: 'M5.25 3.25v9.5 M10.75 3.25v9.5',
  play: 'M4.75 3l7.5 5-7.5 5z',
  stop: 'M3.75 3.75h8.5v8.5h-8.5z',

  up: 'M8 13V3.5 M4 7.25l4-4 4 4',
  left: 'M13 8H3.5 M7.25 4l-4 4 4 4',
  right: 'M3 8h9.5 M8.75 4l4 4-4 4',
  chevronUp: 'M3.75 10L8 5.75 12.25 10',
  chevronDown: 'M3.75 6L8 10.25 12.25 6',
  chevronRight: 'M6 3.75L10.25 8 6 12.25',

  check: 'M3 8.5l3.25 3.25L13 4.75',
  ok: `${circle} M5.25 8.25L7.25 10l3.5-3.75`,
  warning: 'M8 2.25l6.25 11H1.75z M8 6.5v3 M8 11.4v.01',
  error: `${circle} M8 5v3.5 M8 11v.01`,
  info: `${circle} M8 7.5V11 M8 5v.01`,
  waiting: `${circle} M8 4.75V8l2.25 1.5`,
  key: 'M10.25 9a3.25 3.25 0 1 0-3.1-2.25L2 11.9V14h2.75v-1.75H6.5V10.5h1.6l.95-.95 M11 5.01v-.01',
  lock: 'M3.75 7.25h8.5v6h-8.5z M5.5 7.25V5a2.5 2.5 0 0 1 5 0v2.25',
  unlock: 'M3.75 7.25h8.5v6h-8.5z M5.5 7.25V4.5a2.5 2.5 0 0 1 4.9-.7',
  eye,
  eyeOff: `${eye} M2.5 2.5l11 11`,
  settings: 'M2.25 5h5.25 M11 5h2.75 M9.25 6.75a1.75 1.75 0 1 0 0-3.5 1.75 1.75 0 0 0 0 3.5z M2.25 11H5 M8.5 11h5.25 M6.75 12.75a1.75 1.75 0 1 0 0-3.5 1.75 1.75 0 0 0 0 3.5z',
  sun: 'M8 10.75a2.75 2.75 0 1 0 0-5.5 2.75 2.75 0 0 0 0 5.5z M8 1.25v1.25 M8 13.5v1.25 M1.25 8H2.5 M13.5 8h1.25 M3.2 3.2l.9.9 M11.9 11.9l.9.9 M12.8 3.2l-.9.9 M4.1 11.9l-.9.9',
  contrast: `${circle} M8 2v12 M10.5 3v10 M12.75 5v6`,
  moon: 'M13.25 9.25A5.5 5.5 0 0 1 6.75 2.75a5.5 5.5 0 1 0 6.5 6.5z',
}

export type IconName = keyof typeof shapes

/** An icon is only decoration: the word next to it, or the label of its button, says what it means. */
export function Icon({ name, className }: { name: IconName; className?: string | undefined }) {
  return (
    <svg
      className={className}
      width="16"
      height="16"
      viewBox="0 0 16 16"
      fill="none"
      stroke="currentColor"
      strokeWidth="1.5"
      strokeLinecap="round"
      strokeLinejoin="round"
      aria-hidden="true"
    >
      <path d={shapes[name]} />
    </svg>
  )
}
