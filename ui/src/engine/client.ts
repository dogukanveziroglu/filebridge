import { EngineError, isAbort } from './errors'
import { type Glance, readGlance } from './preview'
import type {
  Address,
  AskAgain,
  AtSignIn,
  AtSignInChange,
  Change,
  Check,
  Checksum,
  Choose,
  ClearedTransfers,
  Connection,
  ConnectionChange,
  ConnectionCopy,
  Created,
  Draft,
  DraftAddress,
  DraftAnswer,
  Drop,
  DropFolder,
  DropPiece,
  Edit,
  EditAnswer,
  Edits,
  EndedEdit,
  Engine,
  Entry,
  EntryKind,
  EraseTrash,
  ErrorBody,
  Export,
  FileVersions,
  ForgetTrash,
  ForgottenTrash,
  Hello,
  Import,
  ImportChoice,
  Imported,
  ImportSource,
  Info,
  ItemState,
  Job,
  JobChange,
  JobCheck,
  LinksAt,
  Listing,
  Location,
  Lock,
  Look,
  MadeLink,
  NewConnection,
  NewCopy,
  NewDraft,
  NewDrop,
  NewEdit,
  OpenEdit,
  NewExport,
  NewFile,
  NewFolder,
  NewImport,
  NewJob,
  NewLink,
  NewLook,
  NewSession,
  NewTransfer,
  NewVolume,
  NewWalk,
  Provider,
  ProviderSummary,
  RestoreTrash,
  RetryChange,
  Run,
  RunEntries,
  RunEntry,
  RunGroup,
  Runs,
  SavedVersion,
  SaveVersion,
  SendDrop,
  ServerSignIn,
  Session,
  SharedLink,
  ShowLeft,
  Shown,
  NewNotices,
  Notices,
  PageInFront,
  Pause,
  NewPause,
  UnsentRoom,
  Side,
  SignInAnswer,
  Size,
  Speed,
  SpeedLimits,
  SpeedOff,
  StartRun,
  Transfer,
  TransferItems,
  TransferSpeed,
  Trash,
  TrustDecision,
  TypedAddress,
  Unlock,
  Volume,
  VolumeChange,
  Walk,
} from './types'

export type Fetch = (url: string, init: RequestInit) => Promise<Response>

export interface ClientOptions {
  fetch?: Fetch
  /** The session token, asked for at every request because signing in again changes it. */
  token: () => string | null
  /**
   * Called before everything that carries the token, and often a password too. It throws if
   * another program than the engine may be at the address.
   */
  prove: () => Promise<void>
  /** Called when the engine refuses a token, with that token and its answer. */
  onRefused: (token: string | null, error: EngineError) => void
}

type Query = Record<string, string | null | undefined>

/**
 * One method for each route of the engine. It keeps nothing: connections, transfers, volumes and changes are
 * read from the store (store.ts), which also has the methods that change them.
 */
export class EngineClient {
  private readonly fetch: Fetch
  private readonly options: ClientOptions

  constructor(options: ClientOptions) {
    this.options = options
    // A bare reference to window.fetch would lose its "this".
    this.fetch = options.fetch ?? ((url, init) => window.fetch(url, init))
  }

  engine(signal?: AbortSignal): Promise<Engine> {
    return this.json('GET', '/v1/engine', { signal })
  }

  atSignIn(signal?: AbortSignal): Promise<AtSignIn> {
    return this.json('GET', '/v1/at-sign-in', { signal })
  }

  /** It neither starts nor ends an engine now. */
  setAtSignIn(body: AtSignInChange): Promise<AtSignIn> {
    return this.json('PUT', '/v1/at-sign-in', { body })
  }

  shown(signal?: AbortSignal): Promise<Shown> {
    return this.json('GET', '/v1/shown', { signal })
  }

  setShown(body: Shown): Promise<void> {
    return this.json('PUT', '/v1/shown', { body })
  }

  speed(signal?: AbortSignal): Promise<Speed> {
    return this.json('GET', '/v1/speed', { signal })
  }

  setSpeed(body: SpeedLimits): Promise<Speed> {
    return this.json('PUT', '/v1/speed', { body })
  }

  speedOff(body: SpeedOff): Promise<Speed> {
    return this.json('POST', '/v1/speed/off', { body })
  }

  speedOn(): Promise<Speed> {
    return this.json('POST', '/v1/speed/on')
  }

  notices(signal?: AbortSignal): Promise<Notices> {
    return this.json('GET', '/v1/notices', { signal })
  }

  setNotices(body: NewNotices): Promise<Notices> {
    return this.json('PUT', '/v1/notices', { body })
  }

  setFront(body: PageInFront): Promise<void> {
    return this.json('PUT', '/v1/front', { body })
  }

  pause(signal?: AbortSignal): Promise<Pause> {
    return this.json('GET', '/v1/pause', { signal })
  }

  pauseAll(body: NewPause): Promise<Pause> {
    return this.json('POST', '/v1/pause', { body })
  }

  resumeAll(): Promise<Pause> {
    return this.json('DELETE', '/v1/pause')
  }

  unsentRoom(signal?: AbortSignal): Promise<UnsentRoom> {
    return this.json('GET', '/v1/changes/room', { signal })
  }

  setTransferSpeed(id: string, body: TransferSpeed): Promise<Transfer> {
    return this.json('PUT', path`/v1/transfers/${id}/speed`, { body })
  }

  providers(signal?: AbortSignal): Promise<ProviderSummary[]> {
    return this.list('/v1/providers', signal)
  }

  /** The form of one provider. */
  provider(type: string, signal?: AbortSignal): Promise<Provider> {
    return this.json('GET', path`/v1/providers/${type}`, { signal })
  }

  connections(signal?: AbortSignal): Promise<Connection[]> {
    return this.list('/v1/connections', signal)
  }

  connection(id: string, signal?: AbortSignal): Promise<Connection> {
    return this.json('GET', path`/v1/connections/${id}`, { signal })
  }

  /** The answer for an encrypted folder has its password. Nobody can ask for that a second time from here. */
  createConnection(body: NewConnection): Promise<Created> {
    return this.json('POST', '/v1/connections', { body })
  }

  /** Looks whether a folder is encrypted, or whether a password opens it. It can read some files for that, and changes nothing. */
  look(body: NewLook, signal?: AbortSignal): Promise<Look> {
    return this.json('POST', '/v1/encryption/look', { body, signal })
  }

  /** Opens a vault of Cryptomator. What has waited for it goes on. */
  unlock(id: string, body: Unlock): Promise<Connection> {
    return this.json('POST', path`/v1/connections/${id}/unlock`, { body })
  }

  /** With `anyway`, it goes also while a transfer or a program reads there. */
  lock(id: string, body: Lock = {}): Promise<Connection> {
    return this.json('POST', path`/v1/connections/${id}/lock`, { body })
  }

  changeConnection(id: string, body: ConnectionChange): Promise<Connection> {
    return this.json('PATCH', path`/v1/connections/${id}`, { body })
  }

  /** Makes a second one with the same sign-in. A repeated request makes a third one. */
  copyConnection(id: string, body: NewCopy): Promise<ConnectionCopy> {
    return this.json('POST', path`/v1/connections/${id}/copies`, { body })
  }

  /** A file with connections, without passwords. The page saves it. */
  exportConnections(body: NewExport): Promise<Export> {
    return this.json('POST', '/v1/exports', { body })
  }

  /** What somebody means with an address. No server is asked. */
  address(body: TypedAddress, signal?: AbortSignal): Promise<Address> {
    return this.json('POST', '/v1/addresses', { body, signal })
  }

  /** With `force`, it goes also if things are left there that only filebridge knows of. */
  async deleteConnection(id: string, force = false): Promise<void> {
    await this.send('DELETE', path`/v1/connections/${id}`, { query: { force: force ? 'true' : null } })
  }

  /** Begins to set up a connection whose provider asks questions, or signs in again. */
  createDraft(body: NewDraft): Promise<Draft> {
    return this.json('POST', '/v1/drafts', { body })
  }

  draft(id: string, signal?: AbortSignal): Promise<Draft> {
    return this.json('GET', path`/v1/drafts/${id}`, { signal })
  }

  answerDraft(id: string, body: DraftAnswer): Promise<Draft> {
    return this.json('POST', path`/v1/drafts/${id}/answer`, { body })
  }

  /** The address at which a browser on another computer has ended. */
  pasteAddress(id: string, body: DraftAddress): Promise<Draft> {
    return this.json('POST', path`/v1/drafts/${id}/address`, { body })
  }

  retryDraft(id: string, step: number): Promise<Draft> {
    return this.json('POST', path`/v1/drafts/${id}/retry`, { body: { step } })
  }

  /** Nothing of it was saved. */
  async deleteDraft(id: string, signal?: AbortSignal): Promise<void> {
    await this.send('DELETE', path`/v1/drafts/${id}`, { signal })
  }

  /** Where the settings of other programs are, or usually would be. */
  importSources(signal?: AbortSignal): Promise<ImportSource[]> {
    return this.list('/v1/imports/sources', signal)
  }

  /** Reads such a file and shows what can be taken over. */
  newImport(body: NewImport): Promise<Import> {
    return this.json('POST', '/v1/imports', { body })
  }

  importPreview(id: string, signal?: AbortSignal): Promise<Import> {
    return this.json('GET', path`/v1/imports/${id}`, { signal })
  }

  /** Saves the chosen ones, all or none, and ends the preview. */
  takeOver(id: string, body: ImportChoice): Promise<Imported> {
    return this.json('POST', path`/v1/imports/${id}/connections`, { body })
  }

  async deleteImport(id: string): Promise<void> {
    await this.send('DELETE', path`/v1/imports/${id}`)
  }

  /** Opens the connection and lists its root. */
  check(id: string, signal?: AbortSignal): Promise<Check> {
    return this.json('POST', path`/v1/connections/${id}/check`, { signal })
  }

  /** Forgets the certificates that the user has accepted for a connection. */
  async distrust(id: string): Promise<void> {
    await this.send('DELETE', path`/v1/connections/${id}/certificates`)
  }

  /** Begins a sign-in to an SSH server that asks the user something, or joins the one that is on its way. Only when the user has asked for it. */
  beginSignIn(connection: string): Promise<ServerSignIn> {
    return this.json('POST', path`/v1/connections/${connection}/sign-in`)
  }

  /** How far it is. The engine waits up to two seconds for news. */
  signInNow(id: string): Promise<ServerSignIn> {
    return this.json('GET', path`/v1/sign-ins/${id}`)
  }

  answerSignIn(id: string, body: SignInAnswer): Promise<ServerSignIn> {
    return this.json('POST', path`/v1/sign-ins/${id}/answer`, { body })
  }

  async endSignIn(id: string): Promise<void> {
    await this.send('DELETE', path`/v1/sign-ins/${id}`)
  }

  async trust(challenge: string, body: TrustDecision): Promise<void> {
    await this.send('POST', path`/v1/trust/${challenge}`, { body })
  }

  /** One page of a folder. Use readFolder (folder.ts), which follows the pages to the end. */
  files(id: string, folder: string, cursor: string | null, signal?: AbortSignal): Promise<Listing> {
    const query = { path: folder || null, cursor }
    return this.json('GET', path`/v1/connections/${id}/files`, { query, signal })
  }

  /** What it would mean to delete or to move something. It can take ten seconds, and changes nothing. */
  size(id: string, what: { path: string; kind: EntryKind; for: 'delete' | 'move' }, signal?: AbortSignal): Promise<Size> {
    return this.json('GET', path`/v1/connections/${id}/size`, { query: { ...what }, signal })
  }

  /** What a link to something can be, and which ones there are. The engine asks the service, for up to 30 seconds. */
  linksAt(id: string, what: { path: string; kind: EntryKind }, signal?: AbortSignal): Promise<LinksAt> {
    return this.json('GET', path`/v1/connections/${id}/links`, { query: { ...what }, signal })
  }

  /** Shares something. Only this answer has the address. If the signal comes first, nobody gets one. */
  makeLink(id: string, body: NewLink, signal: AbortSignal): Promise<SharedLink> {
    return this.json('POST', path`/v1/connections/${id}/links`, { body, signal })
  }

  /** The links that filebridge has made and that still work, of one connection or of all, the newest first. */
  links(query: { connection?: string } = {}, signal?: AbortSignal): Promise<MadeLink[]> {
    return this.list('/v1/links', signal, query)
  }

  /** What a page may show of a file, in the version of a row, or in an old one. Nothing of it stays in the cache of the browser. */
  async preview(id: string, what: Seen | { path: string; version: string }, signal: AbortSignal): Promise<Glance> {
    const response = await this.send('GET', path`/v1/connections/${id}/preview`, { query: 'version' in what ? { ...what } : seen(what), signal })
    let answer: ArrayBuffer
    try {
      answer = await response.arrayBuffer()
    } catch (err) {
      if (isAbort(err)) throw err
      throw badAnswer('the answer of the engine was cut off')
    }
    const glance = readGlance(answer)
    if (!glance) throw badAnswer('the answer of the engine is damaged or was cut off')
    return glance
  }

  /** Everything that is known about one thing. No file is read for it. The engine takes only the two usual kinds, and finds out every other one itself. */
  info(id: string, { path: thing, kind }: { path: string; kind: EntryKind }, signal: AbortSignal): Promise<Info> {
    const query = { path: thing, kind: kind === 'file' || kind === 'folder' ? kind : null }
    return this.json('GET', path`/v1/connections/${id}/info`, { query, signal })
  }

  /** Reads the whole file, and ends as soon as nobody waits for the answer. */
  checksum(id: string, what: Seen, signal: AbortSignal): Promise<Checksum> {
    return this.json('GET', path`/v1/connections/${id}/checksum`, { query: seen(what), signal })
  }

  /** What a service has kept of a file and what filebridge itself has replaced, also of a file that is gone. */
  versions(id: string, file: string, signal?: AbortSignal): Promise<FileVersions> {
    return this.json('GET', path`/v1/connections/${id}/versions`, { query: { path: file }, signal })
  }

  /**
   * Saves a version on this computer. The answer comes after the last byte. If the signal ends it before, nothing stays there, unless the
   * file had its name already.
   */
  saveVersion(id: string, body: SaveVersion, signal: AbortSignal): Promise<SavedVersion> {
    return this.json('POST', path`/v1/connections/${id}/versions/save`, { body, signal })
  }

  /** Makes a folder and returns it as a listing shows it. */
  createFolder(id: string, body: NewFolder): Promise<Entry> {
    return this.json('POST', path`/v1/connections/${id}/folders`, { body })
  }

  /** Makes an empty file. Whatever has the name already stays as it is, and the error is `exists`. */
  createFile(id: string, body: NewFile): Promise<Entry> {
    return this.json('POST', path`/v1/connections/${id}/files`, { body })
  }

  /** Begins to hand over files. Use HandOvers (handover.ts), which does it to the end. */
  createDrop(body: NewDrop, signal: AbortSignal): Promise<Drop> {
    return this.json('POST', '/v1/drops', { body, signal })
  }

  /** Hands over a piece of a file. The same request once more writes it to the same place. */
  async sendPiece(id: string, piece: DropPiece, bytes: ArrayBuffer, signal: AbortSignal): Promise<void> {
    const { n, from, size, ...rest } = piece
    const query = { ...rest, n: String(n), from: String(from), size: String(size) }
    await this.send('PUT', path`/v1/drops/${id}/content`, { query, bytes, signal })
  }

  async makeDropFolder(id: string, body: DropFolder, signal: AbortSignal): Promise<void> {
    await this.send('POST', path`/v1/drops/${id}/folders`, { body, signal })
  }

  /** Lets the engine copy what it has got. The same request once more gives the same transfer. */
  sendDrop(id: string, body: SendDrop, signal: AbortSignal): Promise<Transfer> {
    return this.json('POST', path`/v1/drops/${id}/send`, { body, signal })
  }

  /** The error is `in_use` with the transfer if it was sent already. */
  async deleteDrop(id: string, signal: AbortSignal): Promise<void> {
    await this.send('DELETE', path`/v1/drops/${id}`, { signal })
  }

  /** Begins a way through all folders below some places. Use WalkFollower (walks.ts), which follows it to its end. */
  startWalk(body: NewWalk): Promise<Walk> {
    return this.json('POST', '/v1/walks', { body })
  }

  /** The walk, with the hits behind a cursor. Those before it are gone then. */
  walk(id: string, cursor: string | null): Promise<Walk> {
    return this.json('GET', path`/v1/walks/${id}`, { query: { cursor } })
  }

  async goOnWithWalk(id: string): Promise<void> {
    await this.send('POST', path`/v1/walks/${id}/go_on`)
  }

  async stopWalk(id: string): Promise<void> {
    await this.send('DELETE', path`/v1/walks/${id}`)
  }

  transfers(signal?: AbortSignal): Promise<Transfer[]> {
    return this.list('/v1/transfers', signal)
  }

  transfer(id: string, signal?: AbortSignal): Promise<Transfer> {
    return this.json('GET', path`/v1/transfers/${id}`, { signal })
  }

  /** One page of the files of a transfer; `next` is the cursor of the following page. */
  transferItems(
    id: string,
    query: { state?: ItemState; cursor?: string | null } = {},
    signal?: AbortSignal,
  ): Promise<TransferItems> {
    return this.json('GET', path`/v1/transfers/${id}/items`, { query: { ...query }, signal })
  }

  createTransfer(body: NewTransfer): Promise<Transfer> {
    return this.json('POST', '/v1/transfers', { body })
  }

  controlTransfer(id: string, action: 'pause' | 'resume' | 'cancel' | 'retry', signal?: AbortSignal): Promise<Transfer> {
    return this.json('POST', path`/v1/transfers/${id}/` + action, { signal })
  }

  /** Makes a transfer that brings back what another one has put into the trash. */
  restoreTransfer(id: string): Promise<Transfer> {
    return this.json('POST', path`/v1/transfers/${id}/restore`)
  }

  /** One page of the trash of a connection, or of all of them. `replaced` and `transfer` are as in TrashFilter. */
  trash(
    query: { connection?: string | null; replaced?: boolean; transfer?: string; run?: string; cursor?: string | null } = {},
    signal?: AbortSignal,
  ): Promise<Trash> {
    return this.json('GET', '/v1/trash', { query: { ...query, replaced: query.replaced?.toString() }, signal })
  }

  /** Makes a transfer that brings back these entries of the trash. */
  restoreTrash(body: RestoreTrash): Promise<Transfer> {
    return this.json('POST', '/v1/trash/restore', { body })
  }

  /** Makes a transfer that deletes entries of the trash for good. */
  eraseTrash(body: EraseTrash): Promise<Transfer> {
    return this.json('POST', '/v1/trash/erase', { body })
  }

  /** Takes entries off the list of the trash. It touches no file. */
  forgetTrash(body: ForgetTrash): Promise<ForgottenTrash> {
    return this.json('POST', '/v1/trash/forget', { body })
  }

  /** By name, and then the comparisons that nobody has saved, the newest first. An engine without jobs answers with `bad_request`. */
  jobs(signal?: AbortSignal): Promise<Job[]> {
    return this.list('/v1/jobs', signal)
  }

  /** Without a name, it is the comparison of the same two folders again if there is one, with the new options. */
  createJob(body: NewJob): Promise<Job> {
    return this.json('POST', '/v1/jobs', { body })
  }

  /** What a new job could rely on. It asks both servers and changes nothing. */
  checkJob(body: NewJob, signal?: AbortSignal): Promise<JobCheck> {
    return this.json('POST', '/v1/jobs/check', { body, signal })
  }

  changeJob(id: string, body: JobChange): Promise<Job> {
    return this.json('PATCH', path`/v1/jobs/${id}`, { body })
  }

  /** Forgets a job with its memory and its runs. It touches no file, also none in the trash. */
  async deleteJob(id: string): Promise<void> {
    await this.send('DELETE', path`/v1/jobs/${id}`)
  }

  /** Asks again about what somebody has once left as it is. */
  askAgain(id: string, body: AskAgain = {}): Promise<Job> {
    return this.json('POST', path`/v1/jobs/${id}/ask`, { body })
  }

  /** Begins to read both folders. A plan that waits is given up for it. */
  compare(id: string): Promise<Run> {
    return this.json('POST', path`/v1/jobs/${id}/compare`, { body: { unseen: false } })
  }

  /** The runs of a job, the newest first. */
  runs(job: string, cursor: string | null = null, signal?: AbortSignal): Promise<Runs> {
    return this.json('GET', '/v1/runs', { query: { job, cursor }, signal })
  }

  run(id: string, signal?: AbortSignal): Promise<Run> {
    return this.json('GET', path`/v1/runs/${id}`, { signal })
  }

  /** One page of the plan of a run, folder by folder. */
  runEntries(
    id: string,
    query: { group?: RunGroup; to?: Side; folder?: string; state?: RunEntry['state']; cursor?: string | null } = {},
    signal?: AbortSignal,
  ): Promise<RunEntries> {
    return this.json('GET', path`/v1/runs/${id}/entries`, { query, signal })
  }

  /** The parts of a run that are at work now. No other list has them. */
  runParts(id: string, signal?: AbortSignal): Promise<Transfer[]> {
    return this.list('/v1/transfers', signal, { run: id })
  }

  choose(id: string, body: Choose): Promise<Run> {
    return this.json('POST', path`/v1/runs/${id}/choose`, { body })
  }

  /** From here on, files go and come. `seen` stands for the plan that the user has seen. */
  startRun(id: string, body: StartRun): Promise<Run> {
    return this.json('POST', path`/v1/runs/${id}/start`, { body })
  }

  controlRun(id: string, action: 'pause' | 'resume' | 'cancel'): Promise<Run> {
    return this.json('POST', path`/v1/runs/${id}/${action}`)
  }

  /** Ends a run that was cancelled and waits for a server, because that never comes back. */
  giveUpRun(id: string): Promise<Run> {
    return this.json('POST', path`/v1/runs/${id}/cancel`, { body: { give_up: true } })
  }

  async deleteTransfer(id: string): Promise<void> {
    await this.send('DELETE', path`/v1/transfers/${id}`)
  }

  clearTransfers(): Promise<ClearedTransfers> {
    return this.json('POST', '/v1/transfers/clear')
  }

  /** The folders of connections that this computer shows, by name. */
  volumes(signal?: AbortSignal): Promise<Volume[]> {
    return this.list('/v1/volumes', signal)
  }

  /** The new one is off. */
  createVolume(body: NewVolume): Promise<Volume> {
    return this.json('POST', '/v1/volumes', { body })
  }

  changeVolume(id: string, body: VolumeChange): Promise<Volume> {
    return this.json('PATCH', path`/v1/volumes/${id}`, { body })
  }

  /** Only one that is off can go. */
  async deleteVolume(id: string): Promise<void> {
    await this.send('DELETE', path`/v1/volumes/${id}`)
  }

  /** The answer comes when programs can use the folder. */
  mountVolume(id: string): Promise<Volume> {
    return this.json('POST', path`/v1/volumes/${id}/mount`)
  }

  /** The answer comes when nothing is mounted there any more. Without `force`, it stays while programs use it, and the error names them. */
  unmountVolume(id: string, force: boolean): Promise<Volume> {
    return this.json('POST', path`/v1/volumes/${id}/unmount`, { body: { force } })
  }

  /** What programs have saved in volumes and what is not at the servers yet, the oldest first. */
  changes(signal?: AbortSignal): Promise<Change[]> {
    return this.list('/v1/changes', signal)
  }

  /** Sends one again. `path` is another place in the same connection. */
  retryChange(id: string, body: RetryChange): Promise<Change> {
    return this.json('POST', path`/v1/changes/${id}/retry`, { body })
  }

  /** Sends a copy of what a program is still writing. */
  sendChange(id: string): Promise<Change> {
    return this.json('POST', path`/v1/changes/${id}/send`)
  }

  /** Saves a copy in a folder of this computer. The answer has its name, because nothing is replaced. */
  saveChange(id: string, folder: Location): Promise<Entry> {
    return this.json('POST', path`/v1/changes/${id}/save`, { body: folder })
  }

  /** Deletes one for good, but only the version that the user has seen. */
  async giveUpChange(id: string, version: number): Promise<void> {
    await this.send('DELETE', path`/v1/changes/${id}`, { query: { version: String(version) } })
  }

  /** The files of servers that are open in programs, the newest first. */
  edits(signal?: AbortSignal): Promise<Edits> {
    return this.json('GET', '/v1/edits', signal ? { signal } : {})
  }

  /** Opens one, or returns the edit that is there. The copy comes later. */
  newEdit(body: NewEdit): Promise<Edit> {
    return this.json('POST', '/v1/edits', { body })
  }

  /** Shows the folder of something that is left in the file manager. */
  async showLeft(body: ShowLeft): Promise<void> {
    await this.send('POST', '/v1/edits/show', { body })
  }

  /** Starts the program of one again, or shows the folder of its copy. */
  async openEdit(id: string, body: OpenEdit): Promise<void> {
    await this.send('POST', path`/v1/edits/${id}/open`, { body })
  }

  /** Does what a person has chosen. After `theirs` and `again`, the answer is another edit. */
  answerEdit(id: string, body: EditAnswer): Promise<Edit> {
    return this.json('POST', path`/v1/edits/${id}/answer`, { body })
  }

  /** Ends one and deletes its copy. With a folder of this computer, the copy goes there, and is not sent any more. */
  endEdit(id: string, keep: Location | null): Promise<EndedEdit> {
    return this.json('DELETE', path`/v1/edits/${id}`, keep ? { query: { connection: keep.connection, keep: keep.path } } : {})
  }

  /** The open event stream. Read it with readEvents (events.ts). */
  async events(signal: AbortSignal): Promise<ReadableStream<Uint8Array>> {
    const response = await this.send('GET', '/v1/events', { signal })
    if (!response.body) throw badAnswer('the event stream is empty')
    return response.body
  }

  /** Asks for the proof that proof.ts checks. */
  hello(client: string, nonce: string, signal: AbortSignal): Promise<Hello> {
    return this.json('GET', '/v1/hello', { query: { client, nonce }, signal, anonymous: true })
  }

  /**
   * Exchanges a one-time ticket for a session token. Never repeat it by yourself: the engine
   * takes a second use for a theft and ends the session that the first one has opened.
   */
  signIn(body: NewSession): Promise<Session> {
    return this.json('POST', '/v1/ui/session', { body, anonymous: true })
  }

  private async list<T>(url: string, signal?: AbortSignal, query: Query = {}): Promise<T[]> {
    const items = await this.json<T[]>('GET', url, { query, signal })
    // Something that is not a list must not end up as an empty one on the screen.
    if (!Array.isArray(items)) throw badAnswer('a list was expected')
    return items
  }

  private async json<T>(method: string, url: string, request: Request = {}): Promise<T> {
    const response = await this.send(method, url, request)
    try {
      const answer: T = await response.json()
      return answer
    } catch (err) {
      if (isAbort(err)) throw err
      // Also when the engine has closed the connection in the middle of the answer.
      throw badAnswer('the answer of the engine is damaged or was cut off')
    }
  }

  private async send(method: string, url: string, request: Request = {}): Promise<Response> {
    if (!request.anonymous) await this.options.prove()
    const token = request.anonymous ? null : this.options.token()
    const headers: Record<string, string> = {}
    if (token !== null) headers['Authorization'] = `Bearer ${token}`
    if (request.body !== undefined) headers['Content-Type'] = 'application/json'
    if (request.bytes !== undefined) headers['Content-Type'] = 'application/octet-stream'

    let response: Response
    try {
      response = await this.fetch(url + queryString(request.query), {
        method,
        headers,
        body: request.body === undefined ? (request.bytes ?? null) : JSON.stringify(request.body),
        signal: request.signal ?? null,
        cache: 'no-store',
        credentials: 'omit',
        redirect: 'error',
      })
    } catch (err) {
      if (isAbort(err)) throw err
      throw new EngineError({
        code: 'engine_unreachable',
        message: 'the engine does not answer',
        retryable: true,
      })
    }
    if (response.ok) return response

    const body: Partial<ErrorBody> | null = await response.json().catch(() => null)
    if (typeof body?.error?.code !== 'string') {
      throw badAnswer(`an answer with status ${response.status} that is not from the engine`)
    }
    const error = new EngineError(body.error)
    if (error.code === 'unauthorized' && !request.anonymous) this.options.onRefused(token, error)
    throw error
  }
}

/** The version of a file that a row shows. */
export type Seen = Pick<Entry, 'path' | 'size' | 'mtime'>

/** The engine takes a time only beside a size. */
const seen = ({ path: file, size, mtime }: Seen): Query => ({ path: file, ...(size !== null && { size: String(size), mtime }) })

interface Request {
  body?: object
  /** A body that is no JSON. */
  bytes?: ArrayBuffer
  query?: Query
  signal?: AbortSignal | undefined
  anonymous?: boolean
}

function badAnswer(message: string): EngineError {
  return new EngineError({ code: 'bad_answer', message, retryable: true })
}

/** Builds a path and encodes what is filled in, so that an id cannot reach another route. */
function path(parts: TemplateStringsArray, ...values: string[]): string {
  return String.raw({ raw: parts }, ...values.map(encodeURIComponent))
}

function queryString(query: Query = {}): string {
  const params = new URLSearchParams()
  for (const [name, value] of Object.entries(query)) {
    if (value !== null && value !== undefined) params.set(name, value)
  }
  const text = params.toString()
  return text && `?${text}`
}
