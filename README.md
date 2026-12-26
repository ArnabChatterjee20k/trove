# Trove
Several Google Drive accounts, shown as one drive in the browser.

## Run it
### Once: set up Google
In the [Google Cloud console](https://console.cloud.google.com), without linking a billing account:
1. Create a project and enable the **Google Drive API**. Connecting fails without it.
2. Set up the OAuth consent screen as **External**. Choose personal use if it offers that, otherwise publish it to **production**. In "testing", Google signs you out every 7 days.
3. Create an OAuth client of type **Web application** with the redirect address `http://localhost:8080/api/google/callback`.

### Start
Copy `.env.example` to `.env` and fill it in; the file explains each line. Then:
```sh
docker compose up --build --detach
```
- On this computer: http://localhost:8080
- On a phone on the same Wi-Fi: `http://<this computer's IP address>:8080`

Connect Google accounts on the computer, at `localhost`: Google does not allow sign-in through a plain IP address. After that the phone can use them.

## Work on it
Needs Go 1.27.5 and Node 22. Run `make setup`, then `npx playwright install chromium` in `web`, then `make check`.
