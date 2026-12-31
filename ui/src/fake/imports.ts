import type { ChosenEntry, Connection, Import, ImportChoice, ImportEntry, ImportNote, ImportSource, NewImport, OptionValue, Reference } from '../engine/types'
import { Failure } from './fail'

/** What the imports need from the engine around them. */
interface Around {
  connections: () => readonly Connection[]
  /** Saves one connection. Its server key is known if `trusted`. */
  add: (entry: ImportEntry, label: string, trusted: boolean, buildsOn: Reference[]) => Connection
}

const minutes = 10
const most = 4

const option = (value: string): OptionValue => ({ value })
const secret: OptionValue = { set: true }

type Rough = Partial<Omit<ImportEntry, 'options' | 'notes'>> & {
  options?: Record<string, OptionValue | string>
  notes?: [code: string, field: string, message: string][]
}

function entry(key: string, { options = {}, notes = [], ...rest }: Rough): ImportEntry {
  return {
    key,
    label: key,
    type: 'sftp',
    root: '',
    note: '',
    groups: [],
    start: '',
    download_to: '',
    state: 'ready',
    suggested: true,
    needs: [],
    same_as: '',
    leads_to: [],
    way: '',
    server_key: null,
    builds_on: [],
    ...rest,
    options: Object.fromEntries(Object.entries(options).map(([name, value]) => [name, typeof value === 'string' ? option(value) : value])),
    notes: notes.map(([code, field, message]): ImportNote => ({ code, field, message })),
  }
}

const has = ({ notes }: ImportEntry, ...codes: string[]) => notes.some(({ code }) => codes.includes(code))
/** Whether the engine leaves it to the user to choose the entry. */
const isDoubtful = (each: ImportEntry) => has(each, 'same_entry', 'git_server', 'other_settings', 'read_only')

/** One of each kind that rclone.conf can have. */
const fromRclone = () => [
  entry('nas', {
    options: { host: 'nas.example.com', port: '2222', user: 'me', pass: secret, shell_type: 'unix' },
    notes: [['left_out', 'known_hosts_file', 'known_hosts_file is left out: filebridge asks you itself about the key of a server.']],
  }),
  entry('nas.work', {
    options: { host: 'work.example.com', port: '2222', user: 'me', pass: secret },
    notes: [['inherited', '', 'What this entry does not say itself comes from the entry “nas”, because its name begins like that. rclone does the same.']],
  }),
  entry('photos', {
    type: 'drive',
    options: { scope: 'drive.readonly', token: secret },
    notes: [['shared_sign_in', 'token', 'The other program goes on with the same sign-in. If the service refuses it one day, sign in again.']],
  }),
  entry('cloud', {
    type: 'webdav',
    options: { url: 'https://cloud.example.com/remote.php/dav/files/me', vendor: 'nextcloud', user: 'me', pass: secret },
    notes: [['left_out', 'no_check_certificate', 'no_check_certificate is left out: it makes the connection less secure. If the server needs it, the connection will not work.']],
  }),
  entry('archive', {
    type: 's3',
    options: { provider: 'Wasabi', endpoint: 'archive.example.com', access_key_id: secret, secret_access_key: secret },
    notes: ['global.bwlimit', 'global.transfers', 'global.checkers', 'override.low_level_retries', 'override.timeout'].map((name) => [
      'left_out',
      name,
      `${name} is left out: it changes settings outside of the connection.`,
    ]),
  }),
  entry('music', {
    type: 'pcloud',
    options: { hostname: 'api.example.net', token: secret },
    notes: [
      ['other_address', 'hostname', 'It leads to api.example.net (hostname).'],
      ['shared_sign_in', 'token', 'The other program goes on with the same sign-in. If the service refuses it one day, sign in again.'],
    ],
  }),
  entry('nas again', {
    options: { host: 'nas.example.com', port: '2222', user: 'me', pass: secret },
    notes: [['same_entry', '', 'It is the same as “nas” above.']],
  }),
  entry('Media archive', {
    type: 's3',
    label: 'Media archive (2)',
    options: { provider: 'Minio', endpoint: 'media.example.com', access_key_id: secret, secret_access_key: secret },
    notes: [['name_taken', '', 'Another connection has the name “Media archive” and leads elsewhere.']],
  }),
  entry('team', {
    type: 'webdav',
    options: { url: 'https://cloud.example.com/remote.php/dav/files/team', vendor: 'nextcloud', user: 'team', pass: secret },
    notes: [['looks_like', '', '“Team documents” is the same but for the sign-in, so this can be another account.']],
  }),
  entry('old web host', {
    type: 'ftp',
    options: { host: 'ftp.example.com', user: 'me', explicit_tls: 'true' },
    state: 'needs',
    needs: ['pass'],
    notes: [['password_as_text', 'pass', 'the password is not written as rclone writes it']],
  }),
  entry('backup', {
    options: { host: '192.0.2.10', port: '22', user: 'backup', pass: secret },
    root: '/srv/backup',
    label: 'backup',
    state: 'known',
    same_as: 'c_k3v7m2q9ab4x',
  }),
  entry('prints', {
    type: 'ftp',
    options: { host: 'ftp.example.com', user: 'orders', pass: secret, explicit_tls: 'true' },
    state: 'known',
    same_as: 'c_p2f6s3u7k4vb',
    notes: [['other_secret', '', '“Print shop” leads to the same place, but with another password or key, or none.']],
  }),
  entry('work drive', {
    type: 'onedrive',
    options: { token: secret, drive_id: 'b!fake-1', drive_type: 'business' },
    state: 'known',
    same_as: 'c_d4s8n2k6v9xr',
    notes: [
      [
        'other_sign_in',
        '',
        '“Work files” leads to the same place and has another sign-in, because the service has renewed it or somebody has signed in again.',
      ],
    ],
  }),
  entry('office', {
    type: 'smb',
    root: 'public',
    options: { host: '192.0.2.80', user: 'office', pass: secret, idle_timeout: '5m' },
    notes: [['other_settings', '', '“Office NAS” leads to the same place, but has other settings: idle_timeout.']],
  }),
  entry('secret', {
    type: 'crypt',
    options: { password: secret, password2: secret },
    leads_to: ['nas'],
    builds_on: [{ entry: 'nas', path: 'backup/vault', name: '' }],
  }),
  entry('elsewhere', {
    type: 'crypt',
    state: 'blocked',
    leads_to: ['nas'],
    notes: [
      [
        'built_on',
        '',
        'It is built on the folder /srv/vault at the server of “nas”, and only the server can say where that is. Import “nas” first and check that it works. Then read the file again.',
      ],
    ],
  }),
  entry('through a program', {
    state: 'blocked',
    notes: [['runs_program', 'ssh', 'It can start a program on this computer (ssh). filebridge does not do that.']],
  }),
  entry('minio', {
    type: 's3',
    options: { provider: 'Minio', endpoint: 'http://minio.example.com:9000', access_key_id: secret, secret_access_key: secret },
    state: 'blocked',
    notes: [['not_encrypted', 'endpoint', 'this connection is not encrypted; only servers on this computer may be used without encryption']],
  }),
  entry('company box', {
    type: 'box',
    notes: [['sign_in_later', 'token', 'Its sign-in stays with the other program, because only one can use it. Sign in after the import.']],
  }),
  entry('amazon', {
    type: '',
    state: 'blocked',
    notes: [['unknown_type', '', 'This version of filebridge does not know the service "amazon cloud drive".']],
  }),
]

const known = (address: string, n: number) => ({
  address,
  key_type: 'ssh-ed25519',
  fingerprint: `SHA256:${String.fromCodePoint(65 + (n % 26))}k4XwR8sNfUe1LdTq6BvYp3HjC0mGaO7iS5rKxEt2Wn`,
})

/** What ~/.ssh/config can have. Two keys with a passphrase are behind most of it. */
const fromSSH = () => {
  const everywhere = '/home/user/.ssh/id_ed25519'
  const locked = (host: string, user: string, file = everywhere): Rough => ({
    options: { host, user, key_file: file },
    state: 'needs',
    needs: ['key_file_pass'],
  })
  return [
    entry('build', {
      options: { host: 'build.example.com', user: 'ci', key_file: '/home/user/.ssh/id_ci' },
      server_key: known('build.example.com:22', 1),
      notes: [['reads_file', 'key_file', 'It uses the file /home/user/.ssh/id_ci on this computer.']],
    }),
    entry('router', { options: { host: '192.0.2.1', user: 'root', key_use_agent: 'true' } }),
    entry('web', { ...locked('web2.example.com', 'deploy'), server_key: known('web2.example.com:22', 2) }),
    entry('mail', {
      ...locked('mail.example.com', 'admin'),
      server_key: known('mail.example.com:22', 3),
      notes: [['one_key', 'key_file', 'ssh would also try /home/user/.ssh/id_rsa. A connection has only one key file.']],
    }),
    entry('shop', locked('shop.example.com', 'deploy')),
    entry('code', {
      ...locked('code.example.com', 'git'),
      notes: [['git_server', 'user', 'Servers with the user git keep source code, and most of them list no files.']],
    }),
    entry('lab', {
      ...locked('lab.example.com', 'me', '/home/user/.ssh/keys/lab'),
      notes: [['not_decided', '', 'ssh may use other settings for this server. The file has conditions that only ssh can decide: Match exec in line 35 of config.']],
    }),
    entry('printer', {
      options: { host: '192.0.2.77', user: 'me' },
      state: 'needs',
      needs: ['pass'],
      notes: [
        ['no_key', 'key_file', 'There is no key file for this server.'],
        ['missing', 'pass', 'Enter a password, or use the SSH agent.'],
      ],
    }),
    entry('deploy', {
      ...locked('web.example.com', 'deploy'),
      state: 'known',
      same_as: 'c_a6n3g5z2wq7t',
    }),
    entry('bastion', {
      type: 'ssh',
      options: { host: 'bastion.example.com', user: 'me' },
      state: 'needs',
      needs: ['pass'],
      server_key: known('bastion.example.com:22', 4),
      notes: [['missing', 'pass', 'Enter a password, or use the SSH agent.']],
    }),
    entry('behind', {
      options: { host: 'inside.example.com', user: 'me', key_file: '/home/user/.ssh/id_ci' },
      leads_to: ['bastion'],
      way: 'over bastion',
      notes: [
        ['jump', 'jump', 'It is reached through “bastion”, which comes along with it.'],
        ['reads_file', 'key_file', 'It uses the file /home/user/.ssh/id_ci on this computer.'],
      ],
    }),
    entry('tunnel', {
      options: { host: 'tunnel.example.com', user: 'me' },
      state: 'blocked',
      notes: [['jump', 'ProxyCommand', 'ssh reaches this server through a program, and filebridge starts none.']],
    }),
  ]
}

/** The sites of FileZilla. Without its master password, their own passwords are missing. */
const fromFileZilla = (isOpen: boolean) => {
  const asked: Rough = isOpen
    ? {}
    : {
        state: 'needs',
        needs: ['pass'],
        notes: [['missing', 'pass', 'The password is locked with the master password of FileZilla. Enter the password of the server here.']],
      }
  return [
    entry('Clients/Web shop', {
      ...asked,
      label: 'Web shop',
      type: 'ftp',
      root: '/',
      start: 'htdocs/www',
      download_to: '/home/user/shop',
      groups: ['Clients'],
      note: 'Ask Ayşe first.',
      options: { host: 'shop.example.com', user: 'anna', explicit_tls: 'true', ...(isOpen && { pass: secret }) },
      notes: [
        ...(asked.notes ?? []),
        ['encrypted_now', 'explicit_tls', 'FileZilla does not insist on encryption there. filebridge does: if the server cannot do that, the connection will not work.'],
        ['left_out', '', 'Active mode is left out: filebridge opens every connection itself, as almost all servers want it.'],
      ],
    }),
    entry('Clients/Deploy', {
      label: 'Deploy',
      groups: ['Clients'],
      state: 'needs',
      needs: ['pass'],
      options: { host: 'deploy.example.com', user: 'deploy' },
      notes: [
        ['bad_key', 'key_file', 'The key /home/user/.ssh/deploy.ppk is left out: it is in the form of PuTTY. This makes one in the usual form: puttygen FILE -O private-openssh -o NEWFILE'],
        ['missing', 'pass', 'Enter a password, or use the SSH agent.'],
      ],
    }),
  ]
}

/** What several bookmarks of Cyberduck give. */
const fromCyberduck = (names: readonly string[]) =>
  names.map((name) =>
    entry(name.replace(/\.duck$/, ''), {
      options: { host: 'mac.example.com', user: 'anna' },
      state: 'needs',
      needs: ['pass'],
      notes: [['missing', 'pass', 'Cyberduck and Mountain Duck keep it in the key store of the system, where filebridge does not look. Enter it here.']],
    }),
  )

/** A file of a large company. */
const many = () =>
  Array.from({ length: 200 }, (_, n) =>
    entry(`server-${String(n + 1).padStart(3, '0')}`, {
      options: { host: `server-${n + 1}.example.com`, user: 'me', pass: secret },
      ...(n % 9 === 0 && { state: 'needs' as const, needs: ['pass'] }),
    }),
  )

/**
 * The settings of other programs. The usual file of rclone is encrypted with the password "open", and so are the passwords in the one of
 * FileZilla. A file that is sent gives 200 entries, unless it is encrypted too, has only comments, or has no "[". Several files are
 * bookmarks of Cyberduck.
 */
export class FakeImports {
  readonly sources: ImportSource[] = [
    { source: 'rclone', path: '/home/user/.config/rclone/rclone.conf', found: true, encrypted: true },
    { source: 'ssh', path: '/home/user/.ssh/config', found: true, encrypted: false },
    { source: 'filezilla', path: '/home/user/.config/filezilla/sitemanager.xml', found: true, encrypted: true },
    { source: 'cyberduck', path: '/home/user/.duck/Bookmarks', found: false, encrypted: false },
  ]
  /** Whether the engine knows the SSH agent. */
  agent = true
  private readonly open = new Map<string, { preview: Import; changed: boolean }>()
  private readonly around: Around
  private count = 0

  constructor(around: Around) {
    this.around = around
  }

  /** Another program changes the files, so nothing can be taken from a preview that is open. */
  changeFiles(): void {
    for (const each of this.open.values()) each.changed = true
  }

  /** What happens after ten minutes. */
  expire(): void {
    this.open.clear()
  }

  create({ source: named, data, files, password = '', without_password: without = false }: NewImport): Import {
    if (files) return this.keep('cyberduck', '', fromCyberduck(files.map(({ name }) => name)))
    if (named === '' && data === undefined) throw new Failure('bad_request', 'the source is missing', { field: 'source' })
    const source = named || 'rclone' // the only one of which files are sent here
    const usual = this.sources.find((each) => each.source === source)
    if (!usual) throw new Failure('bad_request', `there is no source "${source}"`, { field: 'source' })
    const text = data === undefined ? null : atob(data)
    if (text === null && !usual.found) throw new Failure('path_not_found', `there is no file ${usual.path}`)
    if (text === '') throw new Error('The screens must not send an empty file: the engine would read the usual one.')
    const encrypted = text === null ? usual.encrypted : text.includes('RCLONE_ENCRYPT_V')
    if (source === 'filezilla') {
      if (password === 'open' || without) return this.keep(source, usual.path, fromFileZilla(!without))
      throw new Failure('password_required', 'the passwords in the file are locked', { field: 'password', source })
    }
    if (encrypted && password !== 'open') {
      throw new Failure('password_required', password ? 'the password does not open the file' : 'the file has a password', { field: 'password' })
    }
    const empty = text?.startsWith('#') === true
    if (text !== null && !empty && !encrypted && !text.includes('[')) {
      throw new Failure('file_invalid', 'filebridge does not know from which program this file is')
    }
    return this.keep(source, text === null ? usual.path : '', text === null || encrypted ? (source === 'ssh' ? fromSSH() : fromRclone()) : empty ? [] : many())
  }

  private keep(source: string, path: string, all: ImportEntry[]): Import {
    const preview: Import = {
      id: `i_${++this.count}`,
      source,
      path,
      expires_at: new Date(Date.now() + minutes * 60_000).toISOString(),
      agent: this.agent,
      warnings: source === 'ssh' ? ['line 12 of config has a word that filebridge does not know, and was left out'] : [],
      entries: all
        .map((each) => this.compared(each))
        .map((each, _, seen) => {
          const waits = seen.some(({ key, state }) => each.leads_to.includes(key) && state === 'needs')
          return { ...each, suggested: each.state === 'ready' && !isDoubtful(each) && !waits }
        }),
    }
    // The oldest one makes room.
    const [oldest] = this.open.keys()
    if (this.open.size >= most && oldest !== undefined) this.open.delete(oldest)
    this.open.set(preview.id, { preview, changed: false })
    return preview
  }

  get(id: string): Import {
    return this.find(id).preview
  }

  remove(id: string): void {
    this.find(id)
    this.open.delete(id)
  }

  /** Saves all of the chosen ones or none. */
  take(id: string, { entries }: ImportChoice): Connection[] {
    const { preview, changed } = this.find(id)
    if (changed) throw new Failure('changed', 'the file has changed since the preview was made')
    if (entries.length === 0) throw new Failure('bad_request', 'nothing was chosen', { field: 'entries' })
    const chosen = entries.map((each) => ({ each, from: this.checked(preview, each) }))
    const waysOf = (from: ImportEntry) => preview.entries.filter(({ key }) => from.leads_to.includes(key))
    // What another one needs comes along, also if nobody has chosen it. The list grows here.
    for (const { from } of chosen) {
      for (const way of waysOf(from)) {
        const isThere = this.around.connections().some(({ id: each }) => each === way.same_as)
        if (isThere || chosen.some((other) => other.from === way)) continue
        chosen.push({ each: { key: way.key }, from: this.checked(preview, { key: way.key }) })
      }
    }
    this.open.delete(id)
    const made = new Map<ImportEntry, Connection>()
    const save = ({ each, from }: (typeof chosen)[number]): string => {
      const done = made.get(from)
      if (done) return done.id
      const ids = new Map(
        waysOf(from).map((way) => {
          const next = chosen.find((other) => other.from === way)
          return [way.key, next ? save(next) : way.same_as] as const
        }),
      )
      const jump = from.builds_on.length === 0 ? ids.values().next().value : undefined
      const whole = jump ? { ...from, options: { ...from.options, jump: option(jump) } } : from
      const folders = from.builds_on.map(({ entry: key, path, name }) => ({ connection: ids.get(key) ?? 'local', path, ...(name && { name }) }))
      const connection = this.around.add(whole, each.label ?? from.label, each.trust === true && from.server_key !== null, folders)
      made.set(from, connection)
      return connection.id
    }
    for (const each of chosen) save(each)
    return [...made.values()]
  }

  private checked({ entries, agent }: Import, { key, label, secrets = {}, use_agent: useAgent = false }: ChosenEntry): ImportEntry {
    const found = entries.find((each) => each.key === key)
    if (!found) throw new Failure('option_invalid', `there is no entry "${key}"`, { entry: key })
    if (found.state === 'blocked') throw new Failure('option_denied', `"${key}" cannot be imported`, { entry: key })
    if (label !== undefined && (label.trim() === '' || label.length > 100)) {
      throw new Failure('option_invalid', 'the label must have 1 to 100 characters', { entry: key, field: 'label' })
    }
    const byAgentAlone = (message: string) => new Failure('option_invalid', message, { entry: key, field: 'use_agent' })
    if (useAgent && !agent) throw byAgentAlone('filebridge cannot find the SSH agent')
    if (useAgent && found.options['pubkey_file']?.value) {
      throw byAgentAlone('the key has a certificate, which only counts with the passphrase of the key')
    }
    if (useAgent && found.notes.some(({ code, field }) => code === 'agent' && field === 'key_file_pass')) {
      throw byAgentAlone('the SSH agent does not have the key of this entry')
    }
    for (const name of found.needs) {
      const byAgent = useAgent && (name === 'pass' || name === 'key_file_pass')
      if (!byAgent && !secrets[name]) throw new Failure('option_invalid', `the option "${name}" is required`, { entry: key, field: name })
      // Any other value is the right one.
      if (secrets[name] === 'wrong') throw new Failure('option_invalid', 'the passphrase does not open the key', { entry: key, field: name })
    }
    const extra = Object.keys(secrets).find((name) => !found.needs.includes(name))
    if (extra !== undefined) throw new Failure('option_invalid', `the option "${extra}" is not missing`, { entry: key, field: extra })
    return found
  }

  /** The entry as `known` if the same connection is there, for example after an import. */
  private compared(each: ImportEntry): ImportEntry {
    // Nobody can see here that two passwords differ, so the entry has to say it.
    const differs = has(each, 'looks_like', 'other_settings')
    const same = this.around.connections().find(({ type, options, label, built_in: builtIn }) => {
      const equal = (name: string) => options[name]?.value === each.options[name]?.value
      return !builtIn && type === each.type && (!differs || label === each.label) && ['host', 'user', 'url', 'endpoint', 'scope'].every(equal)
    })
    if (each.state === 'blocked' || (each.state === 'known' && same)) return each
    if (each.state === 'known') return { ...each, state: each.needs.length > 0 ? 'needs' : 'ready', same_as: '' }
    return same ? { ...each, state: 'known', same_as: same.id } : each
  }

  private find(id: string) {
    const found = this.open.get(id)
    if (!found) throw new Failure('not_found', 'there is no such import, or it is over')
    return found
  }
}
