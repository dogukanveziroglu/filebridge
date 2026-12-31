import type { Address, Connection } from '../engine/types'
import { Failure } from './fail'

// What an address means. It follows internal/address and internal/connection/find.go, but knows only what the screens need.

const kinds: Record<string, string[]> = {
  sftp: ['sftp'],
  ssh: ['sftp'],
  ftps: ['ftp'],
  smb: ['smb'],
  s3: ['s3'],
  davs: ['webdav'],
  https: ['webdav', 'http'],
}
const usualPort = '22'
const names = (path: string) => path.split('/').filter(Boolean)
const refuse = (message: string) => new Failure('option_invalid', message, { field: 'address' })

/** The address of the folder where a connection starts, or "" if none can say it. Here, only SFTP has one. */
export function addressOf({ type, options, root, start }: Connection): string {
  const [host, user, port] = ['host', 'user', 'port'].map((name) => options[name]?.value ?? '')
  if (type !== 'sftp' || options['jump']?.value) return ''
  const folders = [...(root.startsWith('/') ? [] : ['~']), ...names(root), ...names(start)].map(encodeURIComponent)
  return `sftp://${user && `${user}@`}${host}${port && port !== usualPort ? `:${port}` : ''}/${folders.join('/')}`
}

export function readAddress(text: string, saved: readonly Connection[]): Address {
  const none: Address = { matches: [], other_root: [], types: [], label: '', root: '', start: '', options: {}, left_out: [], notes: [] }
  const typed = text.trim()
  const [, scheme, rest = ''] = /^([a-z][a-z\d+.-]*):\/\/(.*)$/i.exec(typed) ?? []
  if (scheme === undefined) {
    const matches = saved.flatMap(({ id, label }) => {
      const name = [id, label].find((each) => typed === each || typed.startsWith(`${each}:`))
      return name === undefined ? [] : [{ connection: id, path: names(typed.slice(name.length + 1)).join('/') }]
    })
    // A connection gets the name of its server, so nas.example:2222 is that port if one leads there.
    const isPort = saved.some(({ options: { host, port } }) => host?.value && typed.endsWith(`${host.value}:${port?.value || usualPort}`))
    if (matches.length > 0 && !isPort) return { ...none, matches }
    if (typed.startsWith('/')) return { ...none, matches: [{ connection: 'local', path: names(typed).join('/') }] }
    if (/^[^:@]+\//.test(typed)) throw refuse('write what kind of server it is in front of the address, such as sftp:// or https://')
  }
  // As in the commands of SSH: anna@nas.example:x is in the home folder, and anna@nas.example:/x is not.
  const bare = typed.replace(/^([^@/]*@[^:/]+):(?!\d+$)(\/?)/, (_, server: string, top: string) => server + (top || '/~/'))
  const types = scheme === undefined ? ['sftp'] : kinds[scheme.toLowerCase()]
  if (!types) throw refuse('filebridge does not know addresses that begin like this one')
  const [, user = '', password, host = '', port = '', path = ''] = /^(?:([^:@/]*)(?::([^@/]*))?@)?([^:@/]+)(?::(\d+))?(\/.*)?$/.exec(scheme === undefined ? bare : rest) ?? []
  if (host === '') throw refuse('the name of the server in the address is not right')
  const [type = ''] = types
  const start = names(path.replace(/(?:%[\da-f]{2})+/gi, (codes) => decodeURIComponent(codes))).filter((name, n) => n > 0 || name !== '~').join('/')
  const root = type === 'sftp' && path !== '' && !path.startsWith('/~') ? '/' : ''
  const options: Record<string, string> =
    type === 'webdav'
      ? { url: `https://${host}${port && `:${port}`}${path}` }
      : type === 's3'
        ? { provider: 'Other', endpoint: `https://${host}` }
        : { host, ...(port && port !== usualPort && { port }) }
  if (user !== '' && type !== 's3') options['user'] = user

  const matches: Address['matches'] = []
  const others: string[] = []
  for (const { id, type: its, options: own, root: from } of saved) {
    const has = (name: string) => own[name]?.value ?? ''
    if (its !== type || has('host') !== host || (has('port') || usualPort) !== (port || usualPort) || (user !== '' && has('user') !== user)) continue
    const [base, whole] = [names(from), names(start)]
    if ((from.startsWith('/') ? '/' : '') === root && base.every((name, n) => name === whole[n])) matches.push({ connection: id, path: whole.slice(base.length).join('/') })
    else others.push(id)
  }
  return {
    ...none,
    matches,
    other_root: matches.length > 0 ? [] : others,
    types: user === '' ? types : types.slice(0, 1), // a list of files on a web page knows no users
    label: host,
    root,
    start: type === 'webdav' ? '' : start,
    options,
    left_out: [...(user !== '' && type === 's3' ? ['access_key_id'] : []), ...(password ? ['password'] : [])],
  }
}
