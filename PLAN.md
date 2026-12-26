# Plan: Trove
Goal: I manage up to 3 of my own Google Drive accounts as one drive, from the browser, without switching accounts.

First usable version (milestones 1 to 3):
1. Log in to Trove and connect up to 3 Google accounts
2. See one combined file list, search it, and see free space per account
3. Upload files or a whole folder, with progress and resume; unchanged files are skipped
4. Download files
5. Create folders, rename, move, trash and restore

Not now: local device adapter, two-way sync, mounted folders, automatic backup, desktop, mobile, Telegram, Appwrite, sharing, encryption of files.

Limits: one user, personal use, no public release, no charges (no billing account linked). Runs in Docker on my computer, open to my home network so my phone can use it.

Design:
- Google access: full, so all existing files show up. Accounts are connected on the computer at localhost (Google refuses plain IP addresses); the phone then just uses them.
- Go server, React frontend, SQLite. Our own HTTP client for the Drive API, as the first storage adapter.
- Upload: browser sends raw pieces (multiples of 256 KiB) -> Go memory -> Drive resumable upload. No multipart forms, nothing on disk.
- After a page reload the browser cannot reopen a file by itself: I select it again and the upload continues.
- SQLite holds the file list (rebuildable), upload progress, settings, and Google logins (encrypted, in a Docker volume). The encryption key lives outside the volume. Losing either means reconnecting accounts, never losing files.
- After the first full listing, only changes are requested from Drive.
- Each file is stored whole in one account. Uploads go to the account I choose, or to one with enough free space.
- Every file keeps ID, size, modified time and checksum. Google Docs/Sheets/Slides have no checksum and need exporting to download.
- Uploading a changed file moves the previous one to an "Older versions" folder beside it, with its date in the name. Google's own versions would disappear after 30 days, and would replace the content before it was checked.
- Unchanged means same path, size and modified time; the checksum is verified after every upload.
- Trove only moves files to trash. It never deletes permanently.
- Thumbnails come from Google when visible; nothing is saved.
- Tests use a fake Google API. No real accounts in CI.

Order (each ends in something I can try):
0. Repo, `check`, CI, Docker, fake Google API
1. App login, one Google account, file upload and download
2. Several accounts: combined list, search, free space (one rough screen approved first)
3. Folder upload, create folders, move, trash, resume, skip unchanged files
4. Thumbnails, previews, older versions, folder download
5. Important folders on two accounts

Owner decides: Google project and accounts, spending, license, public release, deleting data, design direction.
