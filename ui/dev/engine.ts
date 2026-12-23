import { readFileSync } from 'node:fs'
import { join, resolve } from 'node:path'
import type { Plugin } from 'vite'

/** What the engine writes for local clients; see section 7 of docs/design/engine.md. */
interface RuntimeFile {
  url: string
  token: string
}

/**
 * Puts the development server in front of a running engine, the one that was started with
 * FILEBRIDGE_HOME set to `home`. "filebridge ui" would open the screens that are built into the
 * program, so this prints an address that signs a browser in here: at the start, and whenever
 * somebody presses "s".
 */
export function realEngine(home: string): Plugin {
  const file = join(resolve(home), 'run', 'engine.json')
  let engine: RuntimeFile
  try {
    engine = JSON.parse(readFileSync(file, 'utf8'))
  } catch (err) {
    throw new Error(`No engine runs with FILEBRIDGE_HOME=${home}`, { cause: err })
  }
  return {
    name: 'filebridge-engine',
    // The Host header stays as the browser sent it, because the engine compares it with Origin.
    config: () => ({ server: { proxy: { '/v1': { target: engine.url } } } }),
    configureServer(server) {
      const signIn = async () => {
        const answer = await fetch(`${engine.url}/v1/ui/tickets`, {
          method: 'POST',
          headers: { Authorization: `Bearer ${engine.token}` },
        })
        if (!answer.ok) throw new Error(await answer.text())
        const { ticket }: { ticket: string } = await answer.json()
        // Not the port of the configuration, which another program can have taken.
        const address = server.httpServer?.address()
        const port = typeof address === 'object' ? address?.port : undefined
        server.config.logger.info(`\n  Open this within 15 seconds:\n  http://127.0.0.1:${port}/#ticket=${ticket}\n`)
      }
      const orSay = (err: unknown) => server.config.logger.error(`The engine makes no ticket: ${String(err)}`)
      server.httpServer?.once('listening', () => void signIn().catch(orSay))
      server.bindCLIShortcuts({
        customShortcuts: [{ key: 's', description: 'sign a browser in to the engine', action: () => signIn().catch(orSay) }],
      })
    },
  }
}
