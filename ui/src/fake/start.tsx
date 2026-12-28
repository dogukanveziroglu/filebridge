import { FakeEngine } from './engine'
import { addEncrypted, addLinks, addTransfers, addUnsent, addVolumes } from './scenario'
import { onService, ServicePage } from './ServicePage'

const servicePath = '/fake-sign-in'

/**
 * Starts the fake engine for "npm run dev -- --mode fake". The address /gallery shows the components, and /fake-sign-in
 * is the page of a service.
 */
export async function start() {
  const fake = new FakeEngine()
  addTransfers(fake)
  addLinks(fake)
  addEncrypted(fake)
  await addVolumes(fake)
  addUnsent(fake)
  fake.volumes.pause = 600
  fake.delay = 80
  Object.assign(fake.walks, { pace: 3, mostRequests: 20, hasSlowOnes: true })
  fake.run()
  fake.drafts.pause = 700
  fake.drafts.page = window.location.origin + servicePath
  // For the console: fake.offline = true, fake.endSessions(), fake.drafts.expire(), fake.info.warnings.push('...')
  Object.assign(window, { fake })
  const path = window.location.pathname
  if (path === servicePath) return { fetch: fake.fetch, ticket: fake.ticket(), page: <ServicePage /> }
  onService((yes, state) => fake.drafts.browser(yes, state))
  const page = path === '/gallery' ? await gallery() : null
  return { fetch: fake.fetch, ticket: fake.ticket(), page }
}

async function gallery() {
  const { Gallery } = await import('../gallery/Gallery')
  return <Gallery />
}
