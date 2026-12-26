# Status
Working for users now: app login; up to 3 Google accounts as one drive; browse, search, download; upload files and folders; make, rename, move, trash and restore; see files as pictures; look at pictures, videos, sound, PDFs and text; download a folder as a ZIP or an older version of a file; a changed upload keeps the previous file (all tested with the fake Google only).
In progress: nothing; milestone 4 is complete.
Blocked, needs the owner: trying it with real Google. That needs a Google Cloud project, an OAuth client and `.env`; see README.md.
Next: milestone 5 (important folders on two accounts).
Known problems: never tried with real Google or on a real phone. The Docker setup in README.md was tried with the fake: a 300 MB file came back identical, with about 22 MB of memory used and nothing of it left on disk.
Later: show the login page, not raw JSON, when Google returns after a Trove login ended; renew logins with use; revoke access at Google on disconnect. A Google connection that goes silent in the middle of a download has no time limit. On a phone, Back leaves the folder instead of closing the picture. If setting the previous file aside fails, both stay under one name and later uploads leave them alone. If moving A fails after B was picked, the bar shows A again.
