# SIGNL Download-Server

Ein kleiner Server für Filme und Serien, die du in SIGNL herunterladen willst —
**auf dem Server statt auf dem iPhone oder Apple TV**. Er läuft auf einem Mac,
Windows-PC, Linux-Rechner, NAS oder im Docker-Container und braucht keine
Installation weiterer Programme.

Der Server liefert keine Inhalte. Er lädt nur, was SIGNL ihm aus **deinen**
Quellen schickt, und speichert es in einem Ordner.

## Starten

| System  | Wie |
|---------|-----|
| macOS   | Im Terminal `./signl-server` (beim ersten Mal: Rechtsklick → Öffnen, falls macOS warnt). Autostart: `de.deltacode.signl-server.plist` |
| Windows | `start.bat` doppelklicken. Autostart: `autostart-einrichten.bat` |
| Linux   | `./signl-server`. Dauerhaft: `signl-server.service` (Anleitung in der Datei) |
| Docker  | `docker compose up -d` (oder `docker run -d -p 8484:8484 -v signl-data:/data signl-server`) |

Beim Start steht im Fenster bzw. Log:

```
Adresse:   http://192.168.1.20:8484
Schlüssel: 3f9c…
```

Darunter steht ein QR-Code. Er enthält Adresse und Schlüssel — zeig ihn niemandem, dem
du den Server nicht geben willst.

## In SIGNL verbinden

**Einstellungen → Download-Server → Server hinzufügen** → **Code scannen** (iPhone,
iPad, Android-Handy) und den QR-Code aus dem Fenster bzw. Log scannen — oder
Adresse und Schlüssel von Hand eintragen. Im Browser lässt sich der Link unter dem
QR-Code ins Adressfeld einfügen. Danach lässt sich bei jedem Download wählen, wohin er geht, oder in den
Einstellungen ein Standard festlegen („Dieses Gerät" / dein Server).

## Einstellungen (Umgebungsvariablen oder Optionen)

| Variable | Option | Standard | Bedeutung |
|----------|--------|----------|-----------|
| `SIGNL_PORT` | `-port` | 8484 | Port |
| `SIGNL_DATA` | `-data` | `~/SIGNL-Server` (Docker: `/data`) | Hier liegen die Filme (`media/`), der Schlüssel und der Zustand |
| `SIGNL_NAME` | `-name` | Rechnername | Anzeigename in SIGNL |
| `SIGNL_PARALLEL` | `-parallel` | 2 | Gleichzeitige Downloads |
| `SIGNL_TOKEN` | – | wird erzeugt | Eigener Zugangsschlüssel (mind. 16 Zeichen) |
| `SIGNL_ADDRESS` | – | erkannte Netzwerk-Adresse | Adresse im QR-Code, z. B. `http://192.168.1.20:8484`. **In Docker nötig**, sonst gibt es keinen QR-Code (der Container kennt die Adresse des NAS nicht) |
| `SIGNL_QR` | – | 1 | `0` blendet den QR-Code aus |
| `SIGNL_ABLAGE` | – | `mediaserver` | `einfach` = alte Ablage ohne eigene Ordner, Plakat und NFO |
| `SIGNL_ZEITFENSTER` | – | – | z. B. `01:00-07:00`: Downloads nur in diesem Fenster (über Mitternacht geht), Aufnahmen immer |
| `SIGNL_LIMIT` | – | 0 | Bandbreite in MB/s für alle Downloads zusammen (0 = ohne Grenze) |
| `SIGNL_MITTEILUNG` | – | – | Adresse für Mitteilungen: ntfy (`https://ntfy.sh/thema`), Discord- oder Slack-Webhook, sonst JSON |
| `SIGNL_UPDATECHECK` | – | 1 | `0` = nicht bei GitHub nach neuen Versionen sehen |

Alle Einstellungen lassen sich auch in der Web-Oberfläche ändern (nur mit dem Hauptschlüssel);
sie landen in `settings.json` im Datenordner und gelten dann vor den Umgebungsvariablen.
Dort gibt es zusätzlich das Aufräumen: fertige Downloads nach N Tagen löschen, gesehene nach
N Tagen löschen (die SIGNL-App meldet „Gesehen“) und eine Speichergrenze in GB (die ältesten
gehen zuerst, gesehene vor ungesehenen).

`signl-server -show-token` zeigt den Schlüssel noch einmal.

## Ordner

Standard ist die Ablage wie bei Jellyfin, Plex und Emby — der Ordner `media` lässt sich dort direkt einbinden:

```
media/Filme/Titel (2024)/Titel (2024).mkv  + poster.jpg + Titel (2024).nfo
media/Serien/Serie/Season 01/Serie - S01E03 - Folgentitel.mkv  + -thumb.jpg + .nfo
media/Serien/Serie/tvshow.nfo + poster.jpg
media/Aufnahmen/Sender/Sendung (2026-12-20 20.15).ts
```

Bei Streams mit mehreren Tonspuren oder Untertiteln behält der Server alle Sprachen
(bestes Bild, je Sprache die beste Tonspur, Untertitel als `.mkv`).

## Aufnahmen

Die SIGNL-App kann eine Sendung aus dem Programmführer auf dem Server aufnehmen lassen
(SIGNL+, „Aufnehmen“ auf der Sendungsseite) — auch wenn das iPhone oder der Apple TV aus ist.
Der Server startet eine Minute vorher und hört drei Minuten nach dem Ende auf; reißt der
Stream ab, verbindet er sich neu. Aufnahmen landen unter `media/Aufnahmen/`.

## Geräteschlüssel

Verbindet sich die SIGNL-App mit dem Hauptschlüssel (QR-Code), legt sie für sich einen eigenen
Schlüssel an und speichert nur diesen. Unter „Geräte“ in der Web-Oberfläche lässt sich jeder
einzeln sperren. Hinweis: Über iCloud teilen sich deine Apple-Geräte diesen einen Schlüssel.
Geräteschlüssel dürfen alles außer Einstellungen und Schlüsselverwaltung.

## Updates

Einmal am Tag fragt der Server bei GitHub (`api.github.com`, ohne Daten von dir) nach einer
neuen Version und zeigt sie in der Web-Oberfläche und in der App an. Er aktualisiert sich nie
selbst. Abschalten: `SIGNL_UPDATECHECK=0`.

## Sicherheit

* Jede Anfrage braucht den Schlüssel. Ohne ihn antwortet der Server nur mit „401".
* **Stell den Port nicht ungeschützt ins Internet.** Der Server spricht kein HTTPS.
  Für den Zugriff von unterwegs nimm ein VPN (z. B. WireGuard oder das eingebaute
  SIGNL VPN auf dem Router/PC) oder einen Reverse-Proxy mit HTTPS.
* Die Adressen deiner Anbieter (mit Zugangsdaten) gibt der Server nie wieder heraus.

## Streams (HLS)

Normale Dateien lädt der Server direkt. Listen mit der Endung `.m3u8` braucht
`ffmpeg` — im Docker-Image ist es enthalten, sonst bitte installieren
(`brew install ffmpeg`, `apt install ffmpeg`, `winget install ffmpeg`).

## Selbst bauen

Go ab 1.22: `./build.sh 1.0.0` erzeugt alle Pakete in `dist/`. Tests: `go test ./...`.

## Web-Oberfläche

`http://<Adresse>:8484/` zeigt Downloads (Tempo, Restzeit, Anhalten/Fortsetzen), geplante
Aufnahmen, alle Videos im Medienordner („Mediathek“, auch selbst abgelegte), Einstellungen
und Geräteschlüssel. Anmeldung mit dem Schlüssel.
