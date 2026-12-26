# Status
Working for users now: app login; up to 3 Google accounts as one drive; browse, search, download; upload files and folders; make, rename, move, trash and restore (all tested with the fake Google only).
In progress: nothing; the first usable version (milestones 1 to 3) is complete.
Blocked, needs the owner: Google Cloud project and OAuth client, for milestone 1.
Next: the owner tries it with real Google; then milestone 4 (thumbnails, previews, older versions, folder download).
Known problems: the Drive adapter has only been tested against the fake, never against real Google.
Later: show the login page, not raw JSON, when Google returns after a Trove login ended; renew logins with use; revoke access at Google on disconnect. Explain why Google refuses to hand out some files (flagged as harmful).
