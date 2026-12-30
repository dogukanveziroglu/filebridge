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

- `npm run e2e` runs the files `e2e/fake*.spec.ts`. `fake.spec.ts` has a copy from pane to pane, the life of a transfer, new names and folders, a move, one to another connection, a copy that replaces files, the way into the trash and back, the way out of it for good, the question of an object store, a bucket that keeps versions and a folder that goes with the last thing in it, and a sign-in to a service with a second tab, also one that is cancelled. `fake.import.spec.ts` takes connections over from other programs, also with the keys alone and in a narrow window. `fake.jump.spec.ts` reaches a server through another one, in the same two ways. `fake.volumes.spec.ts` uses connections as folders of this computer, `fake.share.spec.ts` makes links to files, and `fake.versions.spec.ts` saves old versions, all with the keys alone and in four widths. `fake.unsent.spec.ts` goes through the files that were not sent, in the same two ways, and with thousands of them. `fake.details.spec.ts` finds a connection, changes its note, groups, folders and server, duplicates it and opens it, in the same ways. `fake.addresses.spec.ts` enters addresses with the keys alone and in a narrow window, and drops one. `fake.browse.spec.ts` uses the clipboard, and drags with Shift and over folders that open. `fake.walks.spec.ts` searches below a folder and works out sizes, with the keys alone and in narrow windows. `fake.hits.spec.ts` cuts, pastes, duplicates and drags what a search has found. `fake.upload.spec.ts` drops files from the disk and chooses them with the keys alone; `desktop.ts` acts like the file manager.
- `FILEBRIDGE_BROWSER=1 go test -run InBrowser ./internal/acceptance`, in the folder above, runs twelve files with the program itself and an SSH server. `e2e/engine.spec.ts` goes from the sign-in to a new server, its key and a copy, gives it a note, a group, two folders and a duplicate, enters a connection again that has never worked, and opens addresses. `e2e/copy.spec.ts` copies in both directions, while the page is loaded again, the key of the server changes and the engine is restarted. `e2e/moves.spec.ts` renames, moves, deletes and puts back, here and at the server. `e2e/between.spec.ts` moves a folder to the server, puts the original back and deletes it for good. `e2e/trash.spec.ts` deletes for good. `e2e/replace.spec.ts` replaces files at the server, saves an old version here, and goes on to the others in the trash. `e2e/volumes.spec.ts` uses a folder of the server as one of this computer, for which Linux has to run it in a namespace of its own: `-exec "$PWD/scripts/alone.sh unshare -Urm"`. `e2e/tabs.spec.ts` has more tabs open than a browser has connections. `e2e/browse.spec.ts` begins in a folder of the server, and makes, pastes and drags files there and here, also those that a search has found. `e2e/upload.spec.ts` drops and chooses files of the disk, which go to the server. `e2e/change.spec.ts` gives a connection another address and another server. `e2e/killed.spec.ts` ends together with the tests that have started it. `browser_test.go` and `browser_linux_test.go` there have the other half of all twelve. They test the screens that are built into the program, so run `npm run build` and `go generate ./internal/webui` first.

Pictures of what has failed are in `node_modules/e2e-results`.

`e2e/killed.spec.ts` belongs to a test of the tests: if they are killed, the browser ends too.

Answer a question with `press('Enter')` on its button. It takes no click before anybody can have read it, and a test is faster than that.

## Structure

| Folder | What is in it |
|---|---|
| `src/engine` | types, client, event stream, store and hooks; everything that talks to the engine |
| `src/app` | the shell: sign-in, navigation, status bar, warnings, colours, addresses |
| `src/components` | the design system |
| `src/screens/files`, `transfers`, `trash`, `unsent`, `shared`, `connections` | one folder for each screen, which `index.tsx` exports as one component |
| `src/lib` | formats, safe text, settings of the browser |
| `src/fake` | the fake engine for development and tests |
| `src/test` | `signedIn()` gives a store with a fake engine behind it |
| `dev` | the connection of the development server to a real engine |
| `e2e` | the browser tests |

A screen uses `engine`, `components`, `icons`, `lib`, `app/router` and `app/blocked`, and nothing from another screen, with these exceptions. `screens/transfers/words.ts` has the words and rules for transfers, and the status bar and all other screens take them from there, so that all of them say the same. `screens/trash/questions.tsx`, `words.ts` and `useWork.ts` ask before something goes for good, and the lines below the panes use them for the originals of a move. `screens/files/place.ts` reads a path that somebody has typed, and `screens/connections/FolderChoice.tsx` uses it for the choice of a folder, also for a file that was not sent. `screens/unsent/words.ts` says what was not sent and what needs the user, for the status bar and Connections too. `screens/files/rows.ts` has the order of names, also for the list of connections. `volumeWords.ts` and `importWords.ts` under Connections have the words for why a server is waited for, and for a few names out of many (`someOf`). `screens/connections/read.ts` reads something once, and the dialogs for a link and for old versions do that too. `screens/unsent/dialogs.tsx` has the choice of a folder of this computer (`useChoice`), also for old versions. All screens stay alive: a hidden one keeps its state, but its effects are stopped until it is visible again.

## Addresses

| Address | What it shows |
|---|---|
| `/files?left=ID:PATH&right=ID:PATH` | the two panes; with only one of them, the other pane stays where it is. The one that is named gets the keys, and is shown if there is room for only one; with both, `&side=right` names it. A pane that a link names shows its folder, and not what a search has found there. With both and without a `side`, as after the back button, the hits stay |
| `/transfers`, `?id=ID`, `&show=failed` | all transfers, one of them, one kind of its files |
| `/trash`, `?connection=ID`, `&show=replaced` | everything that was deleted and is still there, that of one connection, the old versions of files that were replaced |
| `/unsent` | what programs have saved in a folder of this computer and what is not at its server yet |
| `/shared` | the links to files that still work |
| `/connections`, `?add=`, `?add=sftp` | all connections, the choice of a provider, its form |
| `/connections?change=ID` | everything about a connection: its name, note, groups and folders, its server and all other settings |
| `/connections?sign_in=ID` | a new sign-in for a connection that exists; with `&client=new` for another client id, and with `&from=files` for somebody who goes back to Files afterwards |
| `&draft=ID`, after `?add=TYPE` or `?sign_in=ID` | a sign-in that is on its way |
| `/connections?import=`, `?import=ID` | the settings of other programs, and what can be taken over from one of them |

## Data

- A connection begins at its `start`, which a person has chosen, or at its `home`, which only this computer has (`startOf`). If `start` does not exist any more, the pane shows where the connection begins and says so (`lostStart`). `download_to` is a path of this computer with a `/` in front.
- **The list of connections** shows what `useList` leaves of all of them, in an order of `order.ts`, and at first only 200 rows. Whoever takes the user to a row sets `arrived`: then the filter gives way, and the row is drawn. No event says that a connection has changed or was used, so the page `?change=` and the order “Last used” read the list again. `PATCH` gets only what the user has changed, and its answer has the spelling of a group that counts.
- **A secret goes to the engine only with the connection as it was when somebody typed it.** `saveChange`, `saveCopy` and `signInWith` (`change.ts`) send its `where`, so no password reaches another server. A refusal in which `questionIn` finds a question is no error: `ChangeQuestion` asks it, and the answer counts for that one try only.
- `useConnections()`, `useTransfers()`, `useVolumes()` and `useChanges()` return `{ data, error }` from the store, which the event stream keeps up to date. While a program copies a folder, the changes are new ten times a second: whoever needs only an answer about them takes that with `useEngineState`, and is not drawn each time. `useEngine()` returns the store with the methods that change something, such as `startTransfer`, `retryChange` and `deleteConnection`. Use these and not the client, or the lists will not know about the change.
- A browser opens only six connections to one address, for all of its tabs together. So at most three tabs keep an event stream (`places.ts`), and a tab that is out of sight gives its stream up. The others read the lists every two seconds. The store does all that, and a screen notices nothing.
- `useFolder(connection, path)` reads one folder with all of its pages. `useEngine().client` has the routes for everything else.
- **A search below a folder and the size of a folder are walks of the engine**, and `WalkFollower` (`walks.ts`) follows one to its end. It asks one question at a time, because a cursor gives up everything before it, and goes on while another screen is open. Whoever has begun one has to `stop` it, or the engine reads on for five minutes. `useSearch` and `useFolderSizes` (`screens/files`) do that when the pane shows another folder. What `whyNotAll` (`walkWords.ts`) says belongs beside every number and every list of a walk: without it, never say that there is nothing, or that this is all. Hits are rows with folders of their own, and one can lie in another, so `Picked.from` says only where they were looked for. Ask `areIn` whether they are in a folder, add up only `withoutNested`, and let `requestsFor` make the requests. Whatever asks what is in the folder itself takes `view.folder` and not the list, which has the hits. Nobody reads these folders again after a transfer: `takenBy` says which hits it has taken away. The filter of a folder and the engine have the same rule for names, and `lib/match.cases.json` is the table that tests both.
- `PagedList` (`pages.ts`) reads a long list page by page as it comes into sight, and again after `touch()`. The files of a transfer and the trash use it. `head` is what the first page says about the whole list, such as the totals of the trash. `rest()` is for a list that nobody looks at, and `use()` for one that is shown again. `hold(id)` keeps a row in the list, and what is below it, although new ones have pushed them out of the pages.
- **`data: null` or `folder: null` means unknown, never empty.** Show `Loading` or `ErrorPanel`. `EmptyState` is only for something that was read and is empty. A folder with `complete: false` needs a visible note with its `warnings`.
- A new connection is a **draft** first (`useDraft`). Many services want a sign-in in the browser or ask questions, one at a time, and nothing is saved before the last one. An answer names its `step`, so one that comes too late gets `changed`. The id of the draft stands in the address, so a page that is loaded again goes on with it. The engine saves a sign-in in the browser only when somebody has looked at the draft after its end, so `useHiddenDraft` looks as long as another screen is visible. When the id is not in the address any more, `useDraftKeeper` gives the draft up. `giveUp` tells the engine until it has heard it, and says meanwhile that it has not: never show a sign-in as cancelled before. What was on its way when the user has left a page must not change where they are; `isHere` knows that. A draft that the engine does not know can have been saved before: read the connections, and claim nothing else. What is new for a saved connection goes into a draft too if the engine answers `setup_required`. The words for the questions are in `questions.ts`, and a test compares them with the source of rclone, if that is there.
- **The address of a sign-in is a secret for as long as it is open**, and so is the one that the user pastes. They belong into no message, no log and no address of this page.
- A transfer in the state `finished` can have failed files, and a file is only safe when its item is `done`. `failed` does not mean that nothing has happened: if the answer of the server was lost, a thing that was moved or deleted can be at its new place. `size: null` is shown as "–", never as 0; `formatBytes` does that.
- A transfer copies, moves, deletes, puts back, or deletes for good (`erase`). What programs do in a folder of this computer is one too (`volume`), for each hour: nobody can pause, cancel or repeat it, and one file that waits keeps it open for days. Take its words from `wordsFor` and its numbers from `countOf`: only where files are copied (`copiesFiles`) they are counted, everything else counts what the user has chosen. `target` is null for the last three, and `folders` says which folders have to be read again at the end.
- **What was cut or copied** is in the memory of one tab (`screens/files/clipboard.ts`), and the clipboard of the system has its names. It counts only as long as they are still there, so what was copied last wins, in whichever program. Browsers send these keys to the marked text or to the page, so one listener at the document asks which list has the focus. A row is marked as cut wherever a pane shows it, by its connection and its key. A copy into its own folder is a second copy, and without a `target` it goes beside each original: it always keeps both, and the warnings about the new names are left out (`shownWarnings`).
- **Files from other programs** come into the page by a drop, by Ctrl+V or with “Upload…”, and all three go through `useUploads` (`screens/files`). A page gets their content and never their places. So `HandOvers` (`engine/handover.ts`) hands them to the engine in pieces, and then the engine makes a transfer of them. That belongs to the store and not to a screen, and it ends with the page, so the browser asks before it goes. Before the hand-over, while the page reads the folders and asks its question, `useUploads` does the same. If the session ends before that, a message says that nothing was copied. Every request can come twice, except the first. A file is only counted after the answer to its last piece. What the browser cannot read, or what has a name that the engine refuses, is left out and named, also on the other screens (`HiddenHandOvers`), and the others go on. If the last answer is lost for good (`mayRun`), never say that nothing was copied. The browser gives out what was dropped only during the event (`sourcesIn`), says nothing about links, and refuses a file that has changed since. The sources of such a transfer (`isFromPage`) are in a folder of the engine, which nobody has chosen: show none of its paths, and at most 100 of them are there.
- **A copy with the rule `replace` or `update` takes the names of files away**, and nobody can undo it in one step: its `in_trash` is 0, and an old version gets another name when it comes back and its own is taken. So only the buttons and keys that say "Copy" may start one, and the answer to a question about files from another program. A drop from a pane, a move and a new name get `safeRule` (`screens/files/saved.ts`). The choice is not saved, and it holds only in the folder for which it was made, as long as the connection leads there. `files.replaced` says how many old versions the copy has put into the trash. They can be back or gone for good since, and nobody knows whether the new files are still there: never say either. What an update finds `unchanged` is in no other number and in no list, so a transfer can end well with a `total` of 0 (`upToDate`).
- **Another window or a command can lead a connection to another server** while a pane, a selection, a question or a choice here is about files of the old one. The new one can have the same names. So whatever keeps a place in Files forgets it with `useMoved` (`screens/files/moved.ts`), which also looks at the jump servers on the way. A drag and files that the user is still choosing are in no state of React, so they compare when they end. What has begun already ends with `movedError`.
- **A move to another connection** has `originals`, which is null for everything else. Its `files` and `bytes` are those of the copy, and only `originals.done` says what was moved: all files can be there and an original has stayed. So the words for its end and its bar go by the originals. `isAtOriginals` is true when nothing is left to copy. In the list of files an original has no `target`, and is there only if it has stayed or has something new in it; `failedOf` counts these too. An entry of the trash with `moved_to` is such an original. If the engine calls it `unproven`, something in it can be nowhere else, or nobody could look at it, and `problem` says why: never call its copy verified then, and name it with its reason in the question before it goes, also among others (`hasToBeSeen`). No code of a `problem` says that of an original. The question has the warnings of the move too (`warningsOf`): something can have gone along that was never copied. The deletion by filebridge is offered on every server, also where it can only fail, because it looks at each original once more; the question says so there. Nobody is told to delete the originals by hand on the server before each of them has `cannot_erase` from such a try, and the trash has said that all of them are proven, with 0 in `left` of its totals. `in_trash` counts an original only after the last look there. Until then a transfer that waits, or was paused or cancelled, has a warning, `unsettledOf`: never say then that the originals are where they were. `originals.unclear` of those in `in_trash` can still be at their old place: count only the others as in the trash (`certainOf`).
- The trash has two lists, and `replaced` in the filter chooses one of them. An erase of all of them gets the filter of the list that the question was about. What is inside of a chosen folder goes with it, from both lists: `holds` counts it. All old versions of a file have the same name, so a question about one of them names its time and its folder.
- **In an object store, a new place takes time.** A connection with `counts` is one: before a deletion, a move or a new name there, ask `useSizeQuestion` (`screens/files/SizeQuestion.tsx`). It asks the engine for the size, and the user from 1,000 files on. While a step works, `objects` says how far it is, and `objectsText` has the words. Up to a certain moment a cancellation takes the copies back, and after it the engine finishes: `cancelText` says which of the two, and never promise the first one yourself. Nothing says it of a transfer that has stopped in between but its warnings, so `cancelledInStore` goes by their words, which a test compares with `internal/queue/relocate.go`. An entry of the trash with `way: 'versions'` is at no place of its own: its `place` is the old path, where something new can be by now. `keptBy` says how long the bucket keeps it, and `earlier` counts the earlier versions that go with it for good.
- **Only an erase deletes anything for good, and only what is in the trash.** Nobody can undo it, so there is one question before it, with the numbers of what goes. `eraseTrash` gets either the ids of entries, or `seen` from the totals that the question has shown. If the answer is `changed`, something would go that was not among them, and the question has to be asked again with the new numbers. An erase has only its first 100 things in `sources`, and nobody knows how far it is: show `erased`, which begins at 0 again after a pause or a break, and no percentage. What it could not delete is not tried again from the list of transfers, because it can be something else by now: the way leads to the trash, where the question has the present numbers.
- **A volume** is a folder of this computer that shows a connection, or a part of it. `screens/connections/volumeWords.ts` has its words. The engine asks the server after each mount: `on` says that something has answered since then, and `waiting` without a reason that nobody has answered yet. The dialog also checks the connection after the mount, so a question about a key comes at once. That is no second wrong password, because the engine gives the refusal of a moment ago as the answer. Many servers let nobody list their root, so for a check it is enough if the folder of one of its volumes can be read. The dialog makes a volume and mounts it. If that fails, it removes the volume again, so that the user can correct the form. Only if the engine refuses that too, for example because the folder is mounted and just the answer was lost, the volume stays, and its line says what has become of it. A volume that is `waiting` for the user has the same questions and buttons in the row of its connection as a check that has failed, and never both. A connection is not deleted while one of its volumes is not `off`, and those that are off go with it. All the same, a volume can be left without one, for example after a new store: then it stands above the list. No event tells of a new connection, so the store reads them again when a volume comes that has an unknown one. Only what is still not in that list is `gone`: never take an unknown one for that.
- **A change** is what programs have saved in a volume and what its server does not have. Nothing may sound as if it were there. It can be sent, saved again or deleted while a question about it is open: so a question goes with its file, one that would send it closes when a program deletes it, the page says so, and the end of an old question leaves the next one alone. A new try at the same place replaces the file at the server, also with a `path`, so half a file gets there only after `PartQuestion`. A try of a `deleted` one puts it back. What is `kept` stays on this computer because of its name, and goes with the last volume that shows it, or with the connection: name it before (`GoesToo`).
- **A link gives a file to everybody who has its address**, and nobody can take one to S3 back. So `ShareDialog` says first who can open the file and until when (`linkTerms` in `engine/links.ts`; the command line has the same sentences, and `lib/links.cases.json` is for the tests of both). Its button takes no click before anybody can have read that, and the keys do not begin at it. The address is only in the answer to `makeLink`. It belongs into no message, no log and no address of this page, and the dialog keeps it until the user closes it, whatever the pane behind it shows. Who closes the dialog before the answer ends the request, and the engine gives the link up. If the answer is lost, never say that nothing was shared. No event tells of a link, so the page "Shared" reads its list every five seconds while somebody looks at it. `can` of a connection says whether the menu has "Share…".
- **An old version** is saved by one long request (`saveVersion`), which says no progress. If it ends before the answer, nothing is there, unless the file had its name already: so `VersionsDialog` keeps it until its end or until "Stop", also while another screen is visible, and cannot be closed meanwhile. A click needs no question, because nothing is replaced. No transfer tells the panes of the new file, so the dialog does (`onSaved`), also after "Stop" and after a lost answer. An error about the `folder` leads to the choice of another one, and `changed` or `path_not_found` to a new list. `trust_required` can come here first, because no server is asked for a list of what filebridge has replaced. `engine/versions.ts` has the sentences about a list; the command line has the same ones, and `lib/versions.cases.json` is for the tests of both.
- **An import saves nothing before the user has chosen.** `screens/connections/imports.ts` has the rules: what is chosen at first, one question for each key file and each server key, and what is sent. What was typed stays when the file is read again, but not for an entry that leads somewhere else than before. The preview is in the memory of the engine for ten minutes, with passwords in it, so the page ends it when it is left. The notes of an entry have codes. `importWords.ts` has words for some of them, and the text of the engine is good enough for all others.
- If the error `remote_auth_failed` has the field `client_id`, the service does not take the client id of the connection any more, or its secret. The same sign-in again would only fail, so `needsOtherClient` (`signin.ts`) leads to the fields for another one. A new id without a secret drops the old secret. Jottacloud takes no client id of the user's own (`takesClient`).
- What a check has found out before something was changed says nothing any more, so `run` in `checks.ts` begins one `anew` then. Others can have failed for the same reason, also in a check that was on its way: `checkOthers` waits for its end. That a server without SFTP still leads to others is only known of those whose own check has got an answer at its end, also a question about the key or a refused password (`reachedOf`).
- Never send an import with an empty file: without `data`, the engine reads the file at its usual place.
- Whoever shows a folder leaves out what `isTrash` (`trash.ts`) knows, and marks what a transfer is taking away.
- Every failure is an `EngineError`. Decide by `code` and not by the text; only `givesNoFiles` (`errors.ts`) has to go by the text, because a server without SFTP has no code of its own. The warnings of a transfer have no code, so `isAboutName` and `warningsOf` (`screens/trash/words.ts`) and `unsettledOf` (`screens/transfers/words.ts`) go by their words, which a test compares with `internal/queue`; what they do not know is shown. Unknown codes are normal, because the engine adds new ones. If `isUnsure` is true, only the answer is missing: never say then that nothing has happened, and read the list again.
- `types.ts` follows `internal/wire`. A test compares the two.
- Any program can take the port of an engine that has ended. So the client asks for a proof (`proof.ts`) before it sends the token, except while the event stream is open, and the session ends if the answer is wrong. Never send anything past the client.

## Rules

- **Text from outside** (names, labels, messages) goes through `<Name>` or `visibleText()`. It can hold characters that reorder or hide text. The cases are in `lib/text.cases.json`, a table that tests of the command line tool can read too. A message of a server can also be very long: the class `server-text` keeps it from pushing the buttons away.
- **Focus**: when a button goes away because it has done its work, the focus must not get lost. `Screen` and the panes see to that; `useKeptFocus` does it for other places. A link in a screen that leads to another one gives the focus to the title there.
- **Style** comes from the tokens in `src/styles/tokens.css`, in a CSS module next to the component. No other colours, no gradients. A colour never carries a meaning alone.
- The engine forbids inline scripts, `<style>` elements, `data:` addresses and other servers (Content-Security-Policy). The `style` property of React works.
- **Addresses** are `/files?...`. Use `navigate`, `linkTo` and `useQuery` from `app/router`. Names and paths belong behind the `?`: the engine takes a path that ends like a file for a file.
- The screens need 900 pixels and stay usable at 400. `useMediaQuery` helps, and a column of `VirtualList` has `from`.

## Components

| Component | Use |
|---|---|
| `Button`, `IconButton` | `busy` while the action runs; one `primary` in a view; `off` is the reason why a button cannot be used now |
| `LinkButton` | a page of somebody else, in a new tab that learns nothing about this one |
| `TextField`, `TextArea`, `PasswordField`, `Select`, `Checkbox`, `RadioGroup`, `Switch` | with label, hint and error; `Field` wraps any other control |
| `Tabs`, `Breadcrumb`, `SplitPane`, `Screen` | layout of a screen. `SplitPane` can show `only` one pane and keep the other one as it is |
| `MenuButton`, `useContextMenu` | menus; `Menu` is the part below both |
| `Dialog`, `ConfirmDialog` | open as long as they are rendered; `data-autofocus` marks the first focus. The button of a `ConfirmDialog` that says yes takes no click in the first half second and no second half of a double click, which was meant for something else (`useOwnClick`). `off` says why nobody can say yes yet |
| `toast`, `toastError` | short messages. While a dialog is open they cannot be clicked, so its errors belong inside it |
| `data-tip="..."` | a tooltip for any element |
| `ProgressBar`, `Badge`, `Loading`, `EmptyState` | states |
| `ErrorPanel` | an error with its details. For `trust_required` it asks for the server key itself and then calls `onRetry` |
| `TrustDialog` | the question about the key of an SSH server. A key that has changed is only replaced after the user has typed a word |
| `VirtualList` | a table for any number of rows, with the keys, selection and type-ahead of a file manager |
| `Name` | a name from a server or a user, on one line |

`VirtualList` fills its parent, which must be a flex column with a height. Define `columns`, `keyOf` and `textOf` outside of the component. Give the list a `key` with the folder, `initialKey` for the folder that the user comes back from, and `goTo` for a row that has just appeared. `rowProps` is for dragging. A list that changes by itself gets `onHold`: then the rows stay where they are on the screen when others come or go above them, so that no click hits another row than the one that the user sees.

## Fake engine

It answers like the real one, also with its errors, and forgets everything when the page is loaded again. Its data is in `src/fake/world.ts`, the transfers are in `scenario.ts`. Things to try:

| What | Where |
|---|---|
| a list that can be left with "Stop" after four seconds | "Backup server": `slow`, `very slow` |
| 20,000 entries in pages | "Media archive", `thumbnails` |
| slow, timing out, refused, damaged, incomplete | "Backup server": `slow`, `very slow`, `private`, `damaged`, `links` |
| a full disk while files are handed over | `fake.drops.room = 0` in the console, and later a large number |
| a search with folders that cannot be read, and sizes that are "at least" | "Backup server", from its root |
| a search with more than 10,000 hits, and the question about the cost, here after 20 requests | "Media archive": `thumb`, `master` |
| a sign-in in the browser | "Dropbox"; the link leads to a page of the fake engine with "Yes" and "No" |
| a sign-in and many questions | "Microsoft OneDrive"; only a part of "marketing" finds a site |
| a client id of one's own | "Google Drive" |
| a code that is wrong the first time | "seafile", with the second factor |
| a code with a text message | "iCloud Drive and Photos", with "sms" as the first code |
| a sign-in that has ended, and a transfer that waits for it | "Work files" |
| a client id that the service does not take any more; only another one, or a new secret, helps | "Old photos" |
| a client id that the service does not know | "Dropbox", with `wrong` as the client id |
| a setting that the engine needs before the sign-in | "Zoho", "Infomaniak kDrive" |
| never complete | "Print shop" |
| a link and a special file, which cannot be copied | "This computer", `home/user/Downloads` |
| new and changed server key | "New web server", "Old build server" |
| unreachable | "Office NAS" |
| difficult names | "This computer", `home/user/Documents` |
| an object store that copies for a new name and a deletion; a question from 1,000 files on, and a folder that cannot be copied | "Media archive": `thumbnails`, `cold storage` |
| a bucket that keeps versions, also earlier ones | "Website bucket", and "old campaign" in the trash |
| a trash without a dot in its name | "Print shop" |
| a folder that cannot be deleted for good, because the server is a WebDAV one (`cannot_erase`) | "Shared" of "Team documents", in the trash after it was deleted |
| 10,000 old versions in the trash, and 300 of one file | "Backup server" and "This computer", in the tab "Replaced" |
| a copy that has replaced files, and an update with 9,988 unchanged ones | "Scans", from the start |
| files that nobody can replace (`cannot_move`) | "Media archive" |
| no update, because the times of files are not kept | "Media archive", "Print shop" |
| a folder with another entry of the trash inside of it | "Offer", in the trash |
| an erase that has failed in part, and an entry that is missing | "Old phone" and "holiday.mov", in the trash |
| an entry of which nobody knows whether it is in the trash | "2021 Spring.zip", in the trash |
| an erase that takes a minute | "2019 Raw", from the start |
| settings with a password (it is `open`), and one connection of each kind that rclone can have | "Import", "rclone" |
| in there: the same as a saved one, with another password, with another sign-in, or with other settings | "backup", "prints", "work drive", "office" |
| in there: twice in the file, the name is taken, perhaps another account | "nas again", "Media archive", "team" |
| in there: a password to type, a sign-in after the import, an address that is not the usual one | "old web host", "company box", "music" |
| two keys with a passphrase (`wrong` does not open one), known server keys, a server behind another one | "Import", "SSH" |
| 200 connections to take over; nothing; no such file | "Import", "Another rclone file…" with a `[` in it; with a `#` at the start; without both |
| a folder of this computer in use by a program, with a warning; one that another program has unmounted | "Team documents" |
| a folder that waits because its server is away, or for the user after "Use as a folder…" | "Office NAS"; "New web server", "Old build server", "Work files", "Customer files" |
| files that were not sent: refused, cut off, still open, waiting for a server, deleted | "Team documents" and "Office NAS", under "Not sent" |
| a place that the engine refuses for a folder | `/home/user/Documents`, which has files in it, and `/no/such/folder` |
| a note, groups, and when each one was used | "Backup server", "Website bucket", "Team documents" |
| a duplicate that needs a sign-in of its own | "Box", after it was added with a sign-in |
| links to files, and "Share…" in the menu of a file | "Shared"; "Website bucket", "Media archive" |
| old versions of a file, one of them a deletion | "Website bucket", `index.html`; "Team documents", `Minutes` |
| `in_use`, because a transfer works with it | "This computer", `home/user/Documents/Projects` |

In the console of the browser, `fake.offline = true` breaks the connection, `fake.endSessions()` ends the session, `fake.drafts.portTaken = true` gives the port of the sign-in to another program, `fake.drafts.expire()` lets the time for an answer run out, `fake.drafts.browser(true)` signs in without the page, and `fake.info.warnings.push('...')` adds a warning. `fake.imports.changeFiles()` and `fake.imports.expire()` make an open import useless, and `fake.imports.agent = false` takes the SSH agent away. `fake.info.volumes.problem = { code: 'mount_unavailable', message: '', retryable: false, details: { missing: ['fuse3'] } }` takes away what mounts folders, `fake.volumes.refuses` with such an error lets the next mounts fail, and `fake.volumes.eject(fake.volumes.list()[0].id)` unmounts a folder as another program does. `fake.changes.add('c_7yq4d2xj5mce', 'Minutes/a.odt')` is a program that saves a file. `fake.links.refuses = { code: 'remote_denied', message: 'Access Denied', retryable: false }` lets the service refuse each new link.
