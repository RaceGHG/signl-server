# SIGNL Download Server

A small, dependency-free server that downloads movies and series to **your own storage**
(NAS, PC, Mac, Raspberry Pi) instead of your phone or Apple TV. It is the companion of the
[SIGNL](https://signlplus.delta-code.de/) app for Apple devices.

> **The server provides no content.** It only downloads what you send to it from *your own*
> sources (your IPTV provider, your Jellyfin/Plex server). There are no channel lists, no streams
> and no search for third-party content.

*Deutsch: siehe [unten](#deutsch).*

## Quick start (Docker)

```sh
docker run -d --name signl-server --restart unless-stopped \
  -p 8484:8484 -v ./signl-data:/data \
  ghcr.io/raceghg/signl-server:latest
docker logs signl-server        # shows the address, the access key and a QR code
```

Or with Docker Compose: see [`docker-compose.image.yml`](docker-compose.image.yml).

In SIGNL: **Profile → Settings → Download server → Add server** → **Scan code** (iPhone, iPad,
Android phone) and scan the QR code from the log — or enter the address and the key by hand.
In Docker, set `SIGNL_ADDRESS` (e.g. `http://192.168.1.20:8484`), otherwise no QR code is shown.
The QR code contains the key: don't share it.
Then choose "On <your server>" when you download a title, or set it as the default.

## Without Docker

Download a binary for macOS, Windows or Linux from the
[Releases](../../releases) page (or run `./build.sh`), start it, done. See [LIES-MICH.md](LIES-MICH.md).

## Configuration

| Variable | Option | Default | |
|---|---|---|---|
| `SIGNL_PORT` | `-port` | 8484 | port |
| `SIGNL_DATA` | `-data` | `~/SIGNL-Server` (`/data` in Docker) | media, state and key live here |
| `SIGNL_NAME` | `-name` | host name | name shown in SIGNL |
| `SIGNL_PARALLEL` | `-parallel` | 2 | simultaneous downloads |
| `SIGNL_TOKEN` | – | generated | your own access key (≥ 16 characters) |
| `SIGNL_ADDRESS` | – | detected LAN address | address in the QR code; needed in Docker |
| `SIGNL_QR` | – | 1 | `0` hides the QR code |
| `SIGNL_ABLAGE` | – | `mediaserver` | `einfach` = flat layout without own folders, poster and NFO |
| `SIGNL_ZEITFENSTER` | – | – | e.g. `01:00-07:00`: downloads only in this window (recordings always run) |
| `SIGNL_LIMIT` | – | 0 | bandwidth in MB/s for all downloads together |
| `SIGNL_MITTEILUNG` | – | – | notification URL: ntfy, Discord or Slack webhook, otherwise JSON |
| `SIGNL_UPDATECHECK` | – | 1 | `0` = don't check GitHub for new releases |

All settings (plus cleanup by age, watched state and storage limit) can also be changed in the
web UI with the main key; they are stored in `settings.json`.

Default layout matches Jellyfin/Plex/Emby (`Filme/Title (Year)/…`, `Serien/Show/Season 01/Show - S01E03 - Title.mkv`,
poster and NFO files, recordings under `Aufnahmen/`). Multi-language HLS streams keep every audio
language and subtitles (saved as `.mkv`).

HLS streams (`.m3u8`) need `ffmpeg` (included in the Docker image).

## Security

* Every request needs the access key. Without it the server answers `401`.
* There is **no HTTPS**. Do not expose the port to the internet — use a VPN or a reverse proxy with TLS.
* Provider URLs (which usually contain credentials) are never returned by the API.

## API (v1, `api: 2` in `/info`)

`GET /api/v1/info` · `GET|POST /api/v1/downloads` · `POST /api/v1/downloads/{id}/cancel|retry|pause|resume|stop|watched` ·
`DELETE /api/v1/downloads/{id}` · `GET /api/v1/files/{id}` (range requests) · `POST /api/v1/recordings` ·
`GET /api/v1/library` · `GET /api/v1/library/{id}/file|poster` — main key only: `GET|PUT /api/v1/settings` ·
`POST /api/v1/settings/test-notification` · `GET|POST /api/v1/keys` · `DELETE /api/v1/keys/{id}` —
`Authorization: Bearer <key>` or `?token=<key>`. Device keys (`sg_…`) can be revoked one by one.

Once a day the server asks `api.github.com` for the latest release and shows a hint; it never updates itself.

## Build & test

```sh
go test ./...
./build.sh 1.0.0      # all platforms into dist/
```

MIT licensed. © 2026 DELTACODE Inh. Fabian Hellmann

---

## Deutsch

Ein kleiner Server ohne Abhängigkeiten, der Filme und Serien auf **deinen eigenen Speicher**
(NAS, PC, Mac, Raspberry Pi) lädt — statt aufs iPhone oder den Apple TV. Gegenstück zur
SIGNL-App für Apple-Geräte.

**Der Server liefert keine Inhalte.** Er lädt nur, was du ihm aus *deinen eigenen* Quellen
schickst. Anleitung für Mac, Windows, Linux und NAS: [LIES-MICH.md](LIES-MICH.md).
