import { FakeEngine } from './engine'
import { addTransfers } from './scenario'

/** Starts the fake engine for "npm run dev -- --mode fake". The address /gallery shows the components. */
export async function start() {
  const fake = new FakeEngine()
  addTransfers(fake)
  fake.delay = 80
  fake.run()
  // For the console: fake.offline = true, fake.endSessions(), fake.info.warnings.push('...')
  Object.assign(window, { fake })
  const page = window.location.pathname === '/gallery' ? await gallery() : null
  return { fetch: fake.fetch, ticket: fake.ticket(), page }
}

async function gallery() {
  const { Gallery } = await import('../gallery/Gallery')
  return <Gallery />
}
