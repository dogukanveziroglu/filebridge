import { StrictMode, type ReactNode } from 'react'
import { createRoot } from 'react-dom/client'
import { App } from './app/App'
import { loadTheme } from './app/theme'
import type { Fetch } from './engine/client'
import { EngineProvider } from './engine/hooks'
import { tabSession, takeTicket } from './engine/session'
import { EngineStore } from './engine/store'
import './styles/tokens.css'
import './styles/base.css'

// First of all, so that the ticket is in the address for as short as possible.
let ticket = takeTicket()
loadTheme()

let fetch: Fetch | undefined
let page: ReactNode = <App />
if (import.meta.env.MODE === 'fake') {
  // Only in "npm run dev -- --mode fake"; a normal build leaves all of this out.
  const fake = await (await import('./fake/start')).start()
  fetch = fake.fetch
  ticket ??= fake.ticket
  page = fake.page ?? page
}

const store = new EngineStore({ session: tabSession, ...(fetch && { fetch }) })
void store.start(ticket)

// "filebridge ui" can open its address in this tab, which only changes the part after "#".
window.addEventListener('hashchange', () => {
  const next = takeTicket()
  if (next !== null) void store.start(next)
})
// Other programs can add connections, and there is no event for it.
document.addEventListener('visibilitychange', () => {
  if (document.visibilityState === 'visible') store.refresh()
})

const root = document.getElementById('root')
if (!root) throw new Error('index.html has no element for the page')
createRoot(root).render(
  <StrictMode>
    <EngineProvider store={store}>{page}</EngineProvider>
  </StrictMode>,
)
