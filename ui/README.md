# Web screens

The browser screens of filebridge: React, TypeScript and Vite, with no other library at run time. `filebridge ui` opens them, and the engine serves them from `internal/webui`.

```sh
npm ci --ignore-scripts      # Node.js 20.19 or later
npm run dev -- --mode fake   # without an engine; /gallery shows all components
npm run check                # types, linter, unit tests
npm run e2e                  # the screens in a real browser, with the fake engine
npm run build                # writes dist; "go generate ./internal/webui" takes it from there
```

## With a real engine

The development server can stand in front of a running engine, so that a change is visible at once. Use a folder of its own for this engine, because `npm run dev` reads the owner's token there.

```sh
export FILEBRIDGE_HOME=~/.cache/filebridge-dev   # in every terminal that you use for this
# Once, in the folder above. Without it, the engine puts a key into your keyring.
go run ./cmd/filebridge init --key-file ~/.cache/filebridge-dev.key
go run ./cmd/filebridge engine run   # needs no built screens
npm run dev                          # in ui, in another terminal
```

It prints an address that signs the browser in and works once, for 15 seconds. Press `s` and Enter for a new one. After a restart of the engine, press `r` and Enter, because the engine has another port then. `filebridge ui` is no help here: it opens the screens that were built into the program.

## Browser tests

They need Chromium in the version that belongs to Playwright: `npx playwright install --only-shell chromium`.

- `npm run e2e` runs `e2e/fake.spec.ts`: a copy from pane to pane, the life of a transfer, new names and folders, a move, and the way into the trash and back.
- `FILEBRIDGE_BROWSER=1 go test -run InBrowser ./internal/acceptance`, in the folder above, runs four files with the program itself and an SSH server. `e2e/engine.spec.ts` goes from the sign-in to a new server, its key and a copy. `e2e/copy.spec.ts` copies in both directions, while the page is loaded again, the key of the server changes and the engine is restarted. `e2e/moves.spec.ts` renames, moves, deletes and puts back, here and at the server. `e2e/tabs.spec.ts` has more tabs open than a browser has connections. `browser_test.go` there has the other half of all four. They test the screens that are built into the program, so run `npm run build` and `go generate ./internal/webui` first.

Pictures of what has failed are in `node_modules/e2e-results`.

## Structure

| Folder | What is in it |
|---|---|
| `src/engine` | types, client, event stream, store and hooks; everything that talks to the engine |
| `src/app` | the shell: sign-in, navigation, status bar, warnings, colours, addresses |
| `src/components` | the design system |
| `src/screens/files`, `transfers`, `trash`, `connections` | one folder for each screen, which `index.tsx` exports as one component |
| `src/lib` | formats, safe text, settings of the browser |
| `src/fake` | the fake engine for development and tests |
| `src/test` | `signedIn()` gives a store with a fake engine behind it |
| `dev` | the connection of the development server to a real engine |
| `e2e` | the browser tests |

A screen uses `engine`, `components`, `icons`, `lib`, `app/router` and `app/blocked`, and nothing from another screen, with one exception: `screens/transfers/words.ts` has the words and rules for transfers, and the status bar, the lines below the panes and the trash take them from there, so that all of them say the same. All screens stay alive: a hidden one keeps its state, but its effects are stopped until it is visible again.

## Addresses

| Address | What it shows |
|---|---|
| `/files?left=ID:PATH&right=ID:PATH` | the two panes; with only one of them, the other pane stays where it is |
| `/transfers`, `?id=ID`, `&show=failed` | all transfers, one of them, one kind of its files |
| `/trash`, `?connection=ID` | everything that can be put back, or that of one connection |
| `/connections`, `?add=`, `?add=sftp` | all connections, the choice of a provider, its form |

## Data

- A connection can have a `home`, the folder to show first; this computer begins in the home folder of the user.
- `useConnections()` and `useTransfers()` return `{ data, error }` from the store, which the event stream keeps up to date. `useEngine()` returns the store with the methods that change something, such as `startTransfer`, `restoreTransfer` and `deleteConnection`. Use these and not the client, or the lists will not know about the change.
- A browser opens only six connections to one address, for all of its tabs together. So at most three tabs keep an event stream (`places.ts`), and a tab that is out of sight gives its stream up. The others read the lists every two seconds. The store does all that, and a screen notices nothing.
- `useFolder(connection, path)` reads one folder with all of its pages. `useEngine().client` has the routes for everything else.
- `PagedList` (`pages.ts`) reads a long list page by page as it comes into sight, and again after `touch()`. The files of a transfer and the trash use it.
- **`data: null` or `folder: null` means unknown, never empty.** Show `Loading` or `ErrorPanel`. `EmptyState` is only for something that was read and is empty. A folder with `complete: false` needs a visible note with its `warnings`.
- A transfer in the state `finished` can have failed files, and a file is only safe when its item is `done`. `failed` does not mean that nothing has happened: if the answer of the server was lost, a thing that was moved or deleted can be at its new place. `size: null` is shown as "–", never as 0; `formatBytes` does that.
- A transfer copies, moves, deletes or puts back. Take its words from `wordsFor` and its numbers from `countOf`: only a copy counts files, everything else counts what the user has chosen. `target` is null for a delete and a restore, and `folders` says which folders have to be read again at the end.
- Whoever shows a folder leaves out what `isTrash` (`trash.ts`) knows, and marks what a transfer is taking away.
- Every failure is an `EngineError`. Decide by `code` and not by the text. Unknown codes are normal, because the engine adds new ones.
- `types.ts` follows `internal/wire`. A test compares the two.
- Any program can take the port of an engine that has ended. So the client asks for a proof (`proof.ts`) before it sends the token, except while the event stream is open, and the session ends if the answer is wrong. Never send anything past the client.

## Rules

- **Text from outside** (names, labels, messages) goes through `<Name>` or `visibleText()`. It can hold characters that reorder or hide text. The cases are in `lib/text.cases.json`, a table that tests of the command line tool can read too. A message of a server can also be very long: the class `server-text` keeps it from pushing the buttons away.
- **Focus**: when a button goes away because it has done its work, the focus must not get lost. `Screen` and the panes see to that; `useKeptFocus` does it for other places.
- **Style** comes from the tokens in `src/styles/tokens.css`, in a CSS module next to the component. No other colours, no gradients. A colour never carries a meaning alone.
- The engine forbids inline scripts, `<style>` elements, `data:` addresses and other servers (Content-Security-Policy). The `style` property of React works.
- **Addresses** are `/files?...`. Use `navigate`, `linkTo` and `useQuery` from `app/router`. Names and paths belong behind the `?`: the engine takes a path that ends like a file for a file.
- The screens need 900 pixels and stay usable at 400. `useMediaQuery` helps, and a column of `VirtualList` has `from`.

## Components

| Component | Use |
|---|---|
| `Button`, `IconButton` | `busy` while the action runs; one `primary` in a view; `off` is the reason why a button cannot be used now |
| `TextField`, `TextArea`, `PasswordField`, `Select`, `Checkbox`, `Switch` | with label, hint and error; `Field` wraps any other control |
| `Tabs`, `Breadcrumb`, `SplitPane`, `Screen` | layout of a screen. `SplitPane` can show `only` one pane and keep the other one as it is |
| `MenuButton`, `useContextMenu` | menus; `Menu` is the part below both |
| `Dialog`, `ConfirmDialog` | open as long as they are rendered; `data-autofocus` marks the first focus |
| `toast`, `toastError` | short messages. While a dialog is open they cannot be clicked, so its errors belong inside it |
| `data-tip="..."` | a tooltip for any element |
| `ProgressBar`, `Badge`, `Loading`, `EmptyState` | states |
| `ErrorPanel` | an error with its details. For `trust_required` it asks for the server key itself and then calls `onRetry` |
| `TrustDialog` | the question about the key of an SSH server. A key that has changed is only replaced after the user has typed a word |
| `VirtualList` | a table for any number of rows, with the keys, selection and type-ahead of a file manager |
| `Name` | a name from a server or a user, on one line |

`VirtualList` fills its parent, which must be a flex column with a height. Define `columns`, `keyOf` and `textOf` outside of the component. Give the list a `key` with the folder, `initialKey` for the folder that the user comes back from, and `goTo` for a row that has just appeared. `rowProps` is for dragging.

## Fake engine

It answers like the real one, also with its errors, and forgets everything when the page is loaded again. Its data is in `src/fake/world.ts`, the transfers are in `scenario.ts`. Things to try:

| What | Where |
|---|---|
| 20,000 entries in pages | "Media archive", `thumbnails` |
| slow, timing out, refused, damaged, incomplete | "Backup server": `slow`, `very slow`, `private`, `damaged`, `links` |
| never complete | "Print shop" |
| a link and a special file, which cannot be copied | "This computer", `home/user/Downloads` |
| new and changed server key | "New web server", "Old build server" |
| unreachable | "Office NAS" |
| difficult names | "This computer", `home/user/Documents` |
| no new folders, no moves and no deletes | "Media archive" |
| a trash without a dot in its name | "Print shop" |
| `in_use`, because a transfer works with it | "This computer", `home/user/Documents/Projects` |

In the console of the browser, `fake.offline = true` breaks the connection, `fake.endSessions()` ends the session, and `fake.info.warnings.push('...')` adds a warning.
