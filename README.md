# Trove
Several Google Drive accounts, shown as one drive in the browser.

## Run it
Copy `.env.example` to `.env` and fill it in; the file explains each line. Then:
```sh
docker compose up --build --detach
```
- On this computer: http://localhost:8080
- On a phone on the same Wi-Fi: `http://<this computer's IP address>:8080`

Connect Google accounts on the computer, at `localhost`: Google does not allow sign-in through a plain IP address. After that the phone can use them.

## Work on it
Needs Go 1.27.5 and Node 22. Run `make setup`, then `npx playwright install chromium` in `web`, then `make check`.
