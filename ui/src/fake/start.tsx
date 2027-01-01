import { navigate } from '../app/router'
import { toast } from '../components/Toast'
import { FakeEngine } from './engine'
import { addEncrypted, addJobs, addLinks, addTransfers, addUnsent, addVault, addVolumes } from './scenario'
import { onService, ServicePage } from './ServicePage'

const servicePath = '/fake-sign-in'

/**
 * Starts the fake engine for "npm run dev -- --mode fake". The address /gallery shows the components, and /fake-sign-in
 * is the page of a service. With ?jobs=on, there are two saved jobs, and the panes begin with two folders that differ.
 */
export async function start() {
  const fake = new FakeEngine()
  addTransfers(fake)
  addLinks(fake)
  addEncrypted(fake)
  addVault(fake)
  await addVolumes(fake)
  addUnsent(fake)
  fake.volumes.pause = 600
  fake.delay = 80
  Object.assign(fake.walks, { pace: 3, mostRequests: 20, hasSlowOnes: true })
  fake.run()
  fake.drafts.pause = 700
  fake.drafts.page = window.location.origin + servicePath
  // For the console: fake.offline = true, fake.endSessions(), fake.drafts.expire(), fake.info.warnings.push('...'), toast({ text: '...' })
  Object.assign(window, { fake, toast })
  const query = new URLSearchParams(window.location.search)
  // Another address of the same tab keeps it.
  if (query.get('jobs') === 'on') sessionStorage.setItem('fake.jobs', 'on')
  if (sessionStorage.getItem('fake.jobs') === 'on') {
    const panes = addJobs(fake)
    if (query.has('jobs')) navigate('files', panes, { replace: true })
  }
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
