import type { Challenge, Code, Connection, Details } from '../engine/types'
import type { Secret } from './sealed'
import { daysAgo, type FakeFolder, type FakeNode, file, files, folder, other } from './tree'

export interface FakeConnection extends Connection {
  tree: FakeFolder
  /** The server key that the user has to approve before anything else works. */
  key?: Omit<Challenge, 'id' | 'expires_at'>
  fails?: [code: Code, message: string, details?: Details]
  /** What the server asks at each sign-in, and the answers that it takes. Nobody has signed in as long as `asks_person` is not over. */
  asks?: { text: string; echo: boolean; takes: string[]; isIn?: boolean }
  /** False if files have the time of the upload there, or none. An update cannot work with that. */
  keepsTimes?: false
  /**
   * Only for a bucket that keeps versions, and so what is deleted there: for how many days. 0 means for ever, and null
   * that nobody may read its rules.
   */
  versions?: { days: number | null }
  /** Only for an object store: false if it replaces files although it was asked not to. */
  conditions?: boolean
  /** Only for an encrypted folder. A settled password was used, and never becomes another one. */
  secret?: Secret & { isSettled: boolean }
}

const photo = (n: number) => `IMG_${String(n).padStart(5, '0')}.jpg`

function deep(levels: number): FakeFolder {
  const inside: Record<string, FakeFolder> = levels > 1 ? { [`level ${14 - levels + 2}`]: deep(levels - 1) } : {}
  return folder({ ...inside, 'notes.txt': file(1_830, 90) })
}

const homeFolder = () =>
  folder({
    Desktop: folder({}),
    Documents: folder({
      Contracts: folder(files(38, (n) => `Contract ${2019 + (n % 8)}-${String(n).padStart(3, '0')}.pdf`, 420_000)),
      Projects: folder({
        website: folder({
          src: folder(files(64, (n) => `component-${n}.tsx`, 6_200, 20)),
          'package.json': file(1_204, 3),
          'README.md': file(3_920, 9),
        }),
        'level 1': deep(13),
      }),
      'Çalışma notları': folder({
        'ığdır gezisi.txt': file(2_048, 400),
        'Ünite 3 – ölçüm.ods': file(88_410, 61),
      }),
      'Budget 2026.xlsx': file(48_220, 1.2),
      'Budget 2026 (2).xlsx': file(47_911, 6),
      'empty.txt': file(0, 700),
      'מסמך חשוב.pdf': file(120_400, 210),
      '日本語の資料.pdf': file(3_310_200, 33),
      'invoice\u202efdp.exe': file(912_000, 2),
      'A report with a very long name that somebody has saved from an e-mail without ever looking at it, final version, corrected, really final.docx':
        file(2_404_000, 14),
    }),
    Downloads: folder({
      'debian-13.2.0-amd64-netinst.iso': file(789_000_000, 11),
      'driver-package.zip': file(1_240_000_000, 80),
      'recording.mkv': file(18_700_000_000, 5),
      'sources.tar.zst': file(94_300_000, 44),
      'latest.iso': other('link'),
      'scanner.sock': other('special'),
    }),
    Pictures: folder({
      '2024 Lisbon': folder(files(2_400, photo, 4_800_000)),
      '2025 Mountains': folder(files(310, photo, 6_100_000)),
    }),
    '.config': folder({ 'settings.ini': file(812, 40) }),
  })

/** Files of which a bucket or a Nextcloud has some earlier versions each. */
const withVersions = (nodes: Record<string, FakeNode>, earlier: number): Record<string, FakeNode> =>
  Object.fromEntries(Object.entries(nodes).map(([name, node]) => [name, node.kind === 'file' ? { ...node, earlier } : node]))

const option = (value: string) => ({ value })
const secret = { set: true }

type Chosen = Pick<Connection, 'note' | 'groups' | 'start' | 'download_to' | 'address' | 'used_at' | 'contact' | 'where' | 'builds_on' | 'used_by' | 'servers' | 'certificates' | 'asks_person'>

/** A connection for which nobody has chosen anything, and that nobody has used. None of them leads to another server yet. */
export const noDetails: Chosen = { note: '', groups: [], start: '', download_to: '', address: '', used_at: null, contact: { connection: '', answered_at: null, failed_at: null, failure: null }, where: 'w_1', builds_on: [], used_by: [], servers: [], certificates: [], asks_person: false }

/** The connections at the start. Each has one difficulty that the screens must show. */
export function connections(): FakeConnection[] {
  const all: (Omit<FakeConnection, keyof Chosen> & Partial<Chosen>)[] = [
    {
      id: 'local',
      label: 'This computer',
      type: 'local',
      root: '/',
      options: {},
      built_in: true,
      counts: false,
      can: [],
      home: 'home/user',
      created_at: null,
      tree: folder({
        home: folder({ user: homeFolder() }),
        media: folder({ usb: folder({}) }),
        srv: folder({ backup: folder({}) }),
        root: folder({}, { fails: ['remote_denied', 'the folder "root" cannot be read: permission denied'] }),
      }),
    },
    {
      id: 'c_k3v7m2q9ab4x',
      label: 'Backup server',
      type: 'sftp',
      root: '/srv/backup',
      options: { host: option('192.0.2.10'), user: option('backup'), port: option('22'), pass: secret },
      note: 'In the cellar, on the lowest shelf.\nThe disk on the left was new in March.',
      groups: ['Home'],
      used_at: daysAgo(0.05),
      built_in: false,
      counts: false,
      can: [],
      created_at: daysAgo(210),
      tree: folder({
        daily: folder(files(90, (n) => `backup-${String(n).padStart(3, '0')}.tar.zst`, 2_300_000_000, 90)),
        photos: folder({ '2023 Garden': folder(files(520, photo, 5_200_000)) }),
        slow: folder({ 'at last.txt': file(120, 1) }, { slow: 6 }),
        'very slow': folder({}, { slow: 30, fails: ['remote_timeout', 'the server did not answer for 30 seconds'] }),
        private: folder({}, { fails: ['remote_denied', 'the server refused access to the folder "private"'] }),
        damaged: folder({}, { fails: ['remote_error', 'the server answered with an input/output error for the folder "damaged"'] }),
        links: folder(files(12, (n) => `dataset-${n}.csv`, 640_000), {
          warnings: ['3 entries are left out: they are links whose target cannot be opened, or special files.'],
        }),
        'level 1': deep(13),
      }),
    },
    {
      id: 'c_w5t2hn6p3rzd',
      label: 'Media archive',
      type: 's3',
      root: 'media-archive',
      options: {
        provider: option('Minio'),
        endpoint: option('https://s3.example.com'),
        access_key_id: secret,
        secret_access_key: secret,
      },
      built_in: false,
      counts: true,
      can: ['links'],
      created_at: daysAgo(95),
      keepsTimes: false,
      tree: folder(
        {
          // The engine sends this one in pages.
          thumbnails: folder(files(20_000, (n) => `thumb_${String(n).padStart(6, '0')}.webp`, 14_000, null), {}, null),
          masters: folder(files(140, (n) => `master-${n}.mov`, 31_000_000_000, null), {}, null),
          // An object store would have to copy these, and cannot.
          'cold storage': folder(
            files(12, (n) => `reel-${n}.mov`, 88_000_000_000, null),
            { stays: ['cannot_move', '"reel-1.mov" is archived (GLACIER) and cannot be copied; restore it first with the console of the service'] },
            null,
          ),
          'catalogue.sqlite': file(412_000_000, null),
        },
        {},
        null,
      ),
    },
    {
      id: 'c_h8d3k6v9n2qs',
      label: 'Website bucket',
      type: 's3',
      root: 'example-website',
      options: { provider: option('AWS'), region: option('eu-central-1'), access_key_id: secret, secret_access_key: secret },
      groups: ['Work', 'Customers'],
      used_at: daysAgo(3),
      built_in: false,
      counts: true,
      can: ['links'],
      created_at: daysAgo(60),
      keepsTimes: false,
      versions: { days: 30 },
      tree: folder(
        {
          assets: folder(withVersions(files(3_120, (n) => `asset-${String(n).padStart(4, '0')}.webp`, 41_000, null), 2), {}, null),
          'old pages': folder(withVersions(files(40, (n) => `page-${n}.html`, 9_000, null), 5), {}, null),
          'index.html': { ...file(5_100, null), earlier: 14 },
          'press kit.zip': file(48_000_000, null),
        },
        {},
        null,
      ),
    },
    {
      id: 'c_7yq4d2xj5mce',
      label: 'Team documents',
      type: 'webdav',
      root: '',
      options: {
        url: option('https://cloud.example.com/remote.php/dav/files/team'),
        vendor: option('nextcloud'),
        user: option('team'),
        pass: secret,
      },
      groups: ['Work'],
      used_at: daysAgo(1),
      built_in: false,
      counts: false,
      can: [],
      created_at: daysAgo(30),
      tree: folder(
        {
          Minutes: folder(withVersions(files(52, (n) => `Week ${String(n).padStart(2, '0')}.md`, 9_000), 3)),
          Shared: folder({ 'Plan.gdoc': file(null, 4) }),
          Templates: folder({}),
        },
        { warnings: ['2 entries are left out: the server gave no properties for them.'] },
      ),
    },
    {
      id: 'c_p2f6s3u7k4vb',
      label: 'Print shop',
      type: 'ftp',
      root: '/incoming',
      options: { host: option('ftp.example.com'), user: option('orders'), pass: secret, explicit_tls: option('true') },
      built_in: false,
      counts: false,
      can: [],
      created_at: daysAgo(12),
      keepsTimes: false,
      tree: folder(
        { 'poster-a2.pdf': file(38_000_000, 2), 'cards.pdf': file(4_200_000, 2) },
        { warnings: ['An FTP server can leave entries out without saying so.'] },
      ),
    },
    {
      id: 'c_a6n3g5z2wq7t',
      label: 'New web server',
      type: 'sftp',
      root: '',
      options: { host: option('web.example.com'), user: option('deploy'), key_file: option('/home/user/.ssh/id_ed25519') },
      built_in: false,
      counts: false,
      can: [],
      created_at: daysAgo(0.1),
      key: {
        address: 'web.example.com:22',
        key_type: 'ssh-ed25519',
        fingerprint: 'SHA256:q8Zr1hT0sVwJmP4nXcD7eLkYbU2fGa9oRiN5tM3xWvE',
      },
      tree: folder({ www: folder({ 'index.html': file(5_100, 8) }), logs: folder({}) }),
    },
    {
      id: 'c_r4j7b2e5yd6m',
      label: 'Old build server',
      type: 'sftp',
      root: '/var/builds',
      options: { host: option('192.0.2.44'), user: option('ci'), pass: secret },
      built_in: false,
      counts: false,
      can: [],
      created_at: daysAgo(500),
      key: {
        address: '192.0.2.44:22',
        key_type: 'ssh-ed25519',
        fingerprint: 'SHA256:Vb3KpY7dQxN0aWzR5uJtE8cHmF2sLgO6iT4rXv9kDnA',
        old_fingerprint: 'SHA256:m1CfS6yHqB9wUeZ3nLoGjX5tPkA8vRdI0bV7xN2sTrQ',
      },
      tree: folder({ 'build-1182.tar.gz': file(220_000_000, 3) }),
    },
    {
      id: 'c_z3m5x7c2h6fq',
      label: 'Office NAS',
      type: 'smb',
      root: 'public',
      options: { host: option('192.0.2.80'), user: option('office'), pass: secret },
      built_in: false,
      counts: false,
      can: [],
      created_at: daysAgo(320),
      fails: ['remote_unreachable', 'cannot connect to 192.0.2.80:445: no route to host'],
      tree: folder({}),
    },
    {
      id: 'c_d4s8n2k6v9xr',
      label: 'Work files',
      type: 'onedrive',
      root: '',
      options: { token: secret, drive_id: option('b!fake-1'), drive_type: option('business') },
      built_in: false,
      counts: false,
      can: [],
      created_at: daysAgo(210),
      fails: ['remote_auth_failed', 'the sign-in has ended or was withdrawn'],
      tree: folder({ Offers: folder(files(9, (n) => `Offer ${n}.docx`, 88_000)), 'Holidays.xlsx': file(21_000, 12) }),
    },
    {
      id: 'c_g7h2p5w9q3xk',
      label: 'Old photos',
      type: 'drive',
      root: '',
      options: { token: secret, scope: option('drive') },
      built_in: false,
      counts: false,
      can: [],
      created_at: daysAgo(700),
      fails: [
        'remote_auth_failed',
        'the service does not accept the client id of this connection, or its secret, any more; sign in again with a client id of your own or with a new secret',
        { field: 'client_id' },
      ],
      tree: folder({ '2019': folder(files(40, photo, 4_100_000)) }),
    },
    {
      id: 'c_j5v8w2n4t6yk',
      label: 'Office gateway',
      type: 'ssh',
      root: '',
      options: { host: option('gate.example.com'), user: option('admin'), key_file: option('/home/user/.ssh/id_ed25519') },
      built_in: false,
      counts: false,
      can: [],
      created_at: daysAgo(60),
      tree: folder({}),
    },
    {
      id: 'c_m9b3x6r7q2hd',
      label: 'Database server',
      type: 'sftp',
      root: '',
      options: { host: option('db.internal.example'), user: option('admin'), pass: secret, jump: option('c_j5v8w2n4t6yk') },
      built_in: false,
      counts: false,
      can: [],
      created_at: daysAgo(59),
      key: {
        address: 'db.internal.example:22',
        key_type: 'ssh-ed25519',
        fingerprint: 'SHA256:c5TgN2rKqYw8Lz0PjXeV7mHfD3uBsA9iW1oRtE6xMnQ',
      },
      tree: folder({ dumps: folder(files(14, (n) => `dump-${n}.sql.gz`, 91_000_000, 14)) }),
    },
    {
      id: 'c_t8h4k7z3f9ws',
      label: 'Lab gateway',
      type: 'sftp',
      root: '',
      options: { host: option('lab.internal.example'), user: option('lab'), pass: secret, jump: option('c_j5v8w2n4t6yk') },
      built_in: false,
      counts: false,
      can: [],
      created_at: daysAgo(58),
      tree: folder({ 'read me.txt': file(900, 58) }),
    },
    {
      id: 'c_y6q2e5g8j3nb',
      label: 'Measurements',
      type: 'sftp',
      root: '/data',
      options: { host: option('results.lab.example'), port: option('2222'), user: option('lab'), pass: secret, jump: option('c_t8h4k7z3f9ws') },
      built_in: false,
      counts: false,
      can: [],
      created_at: daysAgo(57),
      tree: folder({ '2026': folder(files(31, (n) => `run-${n}.csv`, 1_200_000, 30)) }),
    },
    {
      id: 'c_n4d7r9m2x5cv',
      label: 'Old gateway',
      type: 'ssh',
      root: '',
      options: { host: option('old-gate.example.com'), user: option('admin'), pass: secret },
      built_in: false,
      counts: false,
      can: [],
      created_at: daysAgo(800),
      fails: ['remote_auth_failed', 'the server refused the sign-in: the password is wrong'],
      tree: folder({}),
    },
    {
      id: 'c_f3s6w8b5h2kp',
      label: 'Customer files',
      type: 'sftp',
      root: '/srv/customers',
      options: { host: option('files.old.example'), user: option('files'), pass: secret, jump: option('c_n4d7r9m2x5cv') },
      built_in: false,
      counts: false,
      can: [],
      created_at: daysAgo(790),
      tree: folder({ Orders: folder(files(8, (n) => `Order ${n}.pdf`, 130_000)) }),
    },
  ]
  return all.map((each) => ({ ...noDetails, ...each }))
}
