F1 Party security notes

What is protected, what is not, and the choices behind it (issue #22). This is not a claim that F1 Party is
fully secure.

Decisions (2026-11-29)

- Parties are open: anyone with the code can join. Codes stay their current length. Guessing is slowed down by
  the wrong-code limit per IP (more than 8 wrong codes in 10 minutes and that IP waits).
- No signing of releases and no Windows code signing. Windows shows its unknown-publisher warning.
- No end-to-end encryption for now. There is no chat. The relay reads party state to enforce the host rules.
  Revisit when chat or other private content is added.

Network paths

- App to relay: wss://jeremyklootwijk.nl/f1party/ws (party) and https://jeremyklootwijk.nl/f1party/...
  (people, friends, teams, pictures, invites). TLS with normal certificate checks, no insecure fallback.
- App to GitHub: https://api.github.com and github.com for updates. A download is only installed when its
  SHA-256 matches the release's checksums.txt; a missing or wrong checksum stops the update.
- App to F1 TV and OpenF1: https, public data only (calendar, content ids).
- Relay to Discord: https webhooks. Webhook URLs are kept on the relay and never sent back to apps.
- Local exceptions:
  - MultiViewer API: http://localhost:10101 (same computer only).
  - The app's own window and control API: http://127.0.0.1 only; the control API refuses requests with an
    Origin header and other host names (no web page or DNS rebinding can drive it).
  - Philips Hue bridge: https on the local network without certificate checks, because bridges use a
    self-signed certificate.

Who can do what in a party

- The relay checks an app's id and secret on connect and sets the member id itself; an unchecked connection
  can't use an id a checked member or the host uses.
- Hosting: the first host, the same app again, the member the host hands the party to, or anyone once the
  host has been gone for 15 seconds. Anyone else is refused (close 4003).
- Only the host moves the party in time; guests can ask for pause and play for everyone (#30).
- Guests ignore host states that can't be right (bad ids, times out of range, too many session changes).
- Relay limits: messages over 4096 bytes are dropped; more than 40 messages in 10 s per connection are
  dropped and more than 200 close it (4008); names and statuses lose control characters and are cut to size;
  a reported drift must be a finite number under a day; at most 50 people per party.

Stored secrets

- config.json in the user config folder (Linux ~/.config/f1party, Windows %AppData%\f1party) holds the app's
  secret and Discord webhooks. It is written readable by the user only (0600 on Linux and macOS; on Windows the
  user profile folder is already private). It is not encrypted with the OS keyring: that would need a keyring
  service on every Linux desktop or extra libraries, which the single-binary rule doesn't allow. Open point.
- hue.json holds the Hue bridge user name, also written owner-only.

Data on the relay

- Party rooms keep the last host state and host record; an empty party counts as gone after a day.
- People: name, picture, friends, teams and inbox entries per app id, kept while used. Friend requests expire
  after 30 days, team and friend links after 7 days.
- Pictures are fetched by app id; anyone who knows an id (party members see them) can load that picture.
