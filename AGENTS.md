# AGENTS.md
What this is: Trove shows up to 3 of the owner's Google Drive accounts as one drive in the browser. Personal use, Docker, Go server, React app.

Commands: `make setup` once, `make check-fast` while working, `make check` before pushing.

Layout:
- `cmd/trove`: starts the server
- `internal/server`: API under `/api`, serves the web app
- `internal/store`: SQLite, our own data (not files)
- `internal/catalog`: keeps the file list in the store up to date
- `internal/storage`: the `Adapter` interface; `storagetest` is the test suite every adapter must pass
- `internal/storage/gdrive`: Google Drive adapter, our own HTTP client
- `internal/fakegoogle`: in-memory Google API for tests
- `web`: React app; `web/e2e`: Playwright tests

Rules:
- Only `gdrive` knows about Google. Everything else uses `storage.Adapter`.
- File content never touches the server's disk: no `ParseMultipartForm`, no temp files.
- Move files to trash only. Never call Drive's permanent delete.
- Upload sessions and tokens are secrets: never log them, never send them to the browser. The store encrypts them.
- The saved file list can be out of date. Before telling the owner a file is safe, ask the storage (`Stat`).
- Uploads are named `….trove-partial`, with a modified time about 20 minutes off, until their checksum matched. One rename sets both. Only files with that ending that the owner didn't edit may be trashed without asking.
- The web app never stores images or file content.
- New Drive behaviour goes into `fakegoogle` first, following Google's docs, not our client.
- New API routes go on the `private` mux, which requires a login.
- Pull requests: about 300 lines, with what, why and proof.

Never: secrets in git, force-push, real accounts in tests or CI.

Work through the loop in HANDOFF.md, one task at a time; its "Done" list applies. State: PLAN.md and STATUS.md.
