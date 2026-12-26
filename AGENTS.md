# AGENTS.md
What this is: Memorylane shows up to 3 of the owner's Google Drive accounts as one drive in the browser. Personal use, Docker, Go server, React app.

Commands: `make setup` once, `make check-fast` while working, `make check` before pushing.

Layout:
- `cmd/memorylane`: starts the server
- `internal/server`: API under `/api`, serves the web app
- `internal/storage`: the `Adapter` interface; `storagetest` is the test suite every adapter must pass
- `internal/storage/gdrive`: Google Drive adapter, our own HTTP client
- `internal/fakegoogle`: in-memory Google API for tests
- `web`: React app; `web/e2e`: Playwright tests

Rules:
- Only `gdrive` knows about Google. Everything else uses `storage.Adapter`.
- File content never touches the server's disk: no `ParseMultipartForm`, no temp files.
- Move files to trash only. Never call Drive's permanent delete.
- Upload sessions and tokens are secrets: never log them, never send them to the browser.
- The web app never stores images or file content.
- New Drive behaviour goes into `fakegoogle` first, following Google's docs, not our client.
- Pull requests: about 300 lines, with what, why and proof.

Never: secrets in git, force-push, real accounts in tests or CI.

Done means: see "Done" in HANDOFF.md. State: PLAN.md and STATUS.md.
