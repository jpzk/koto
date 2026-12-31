# koto web, served by the daemon

koto web is the browser client (clients/mygo). Its bridge, `koto-web`, can
run on its own (clients/mygo/bridge/README.md) or, as described here, as a
child process the koto daemon starts, restarts and stops. Configuration is
flags on `koto daemon`, so the systemd unit's `ExecStart` is the one place
that says whether koto web runs and where it binds:

    ExecStart=/usr/local/bin/koto daemon --web 127.0.0.1:7414 \
        --web-allow-host host.ts.net --web-pair-url https://host.ts.net:8444/ --web-shell

## Flags

- `--web IP:PORT`: serve koto web on this address (an IP literal). Unset:
  no koto web, the daemon behaves exactly as before.
- `--web-allow-host H` (repeatable): extra `Host` header koto-web accepts,
  `host` or `host:port`, e.g. the name `tailscale serve` forwards.
- `--web-pair-url URL`: the URL browsers open koto web at. Needed for
  `koto web pair` to show a QR code.
- `--web-shell`: allow the shared terminal (a logged-in browser gets a
  shell in the guest VMs, as the TUI's /shell).
- `--web-tls-cert F --web-tls-key F`: serve https directly. REQUIRED for a
  non-loopback `--web` (0.0.0.0, a LAN or tailnet IP); the daemon then
  passes koto-web `-allow-remote`. Prefer 127.0.0.1 plus `tailscale serve`.
- `--web-static DIR`: the web client bundle (default
  `/usr/local/lib/koto/web`).
- `--web-bin PATH`: the koto-web binary (default
  `/usr/local/lib/koto/koto-web`, else `koto-web` next to `koto`).

Every value is validated at daemon start and by the installer: IP:PORT
addresses, host names, an http(s) pair URL without userinfo, query or
fragment, absolute paths, and no control characters, whitespace, quotes,
backslash, `$`, `%` or `;` (nothing systemd's `ExecStart` would expand or
split: no directive injection, audit M67).

## Install

`koto install --web 127.0.0.1:7414 --web-allow-host host.ts.net ...` writes
the flags into the unit's `ExecStart`. Re-running `koto install` without
`--web` keeps what the installed unit has; `koto install -no-web` removes
it. The installer refuses file flags the unit's sandbox hides (anything
under /home, /root, /run/user, /tmp, /var/tmp): put certificates in
/etc/koto and the web assets in /usr/local/lib/koto.

The unit's hardening already allows koto-web: `RestrictAddressFamilies`
includes AF_INET/AF_INET6 (bind + the gRPC dial), there are no
`SocketBind*` directives, `ProtectSystem=strict` leaves /usr and /etc
readable, and its session file lives in the state dir (`ReadWritePaths`).

### Where the web assets come from

The release publishes two optional assets, listed as `# web:` lines in the
signed SHA256SUMS: `koto-web_<ver>_<arch>.zst` (the bridge) and
`koto-web-static_<ver>.tar.zst` (the web client, one `web/` folder).

**Updates.** `koto update` and install.sh update an installed web client along
with koto. Installed means: the unit has `--web`, or `koto-web` or `web` exists
in `/usr/local/lib/koto`. Other hosts download nothing extra.

- Both files are checked against the signed SHA256SUMS (and the
  `artifacts.sha256` of the tag). If one does not match, nothing is installed.
- `koto install` replaces binary and folder together while the daemon is
  stopped. If that fails it puts the old pair back, starts the daemon and says so.
- With `--web-bin` or `--web-static` on other paths neither file is touched:
  update both yourself.
- A release without web assets leaves the installed web client as it is.

**Once, when coming from 1.19.0 or older.** `koto update` runs the install.sh of
the version you have, and that one does not know the web client yet. `koto
install` then ends with the command to run, with the new version in it:

    koto update --version <ver> --reinstall

The same goes for `make fetch && make install`.

**First install, or by hand.** Verify first, then replace both:

    V=<ver>; B=https://github.com/jpzk/koto/releases/download/$V
    W=koto-web_${V}_x86_64.zst; S=koto-web-static_$V.tar.zst
    cd "$(mktemp -d)"
    for f in SHA256SUMS SHA256SUMS.asc $W $S; do curl -fLO $B/$f; done
    curl -fsSL https://keys.openpgp.org/vks/v1/by-fingerprint/A6E69ED6BC4779F3281721484CC1AFDE15B64EA3 | gpg --import
    gpg --verify SHA256SUMS.asc SHA256SUMS     # must name that fingerprint
    sed -n 's/^# web: //p' SHA256SUMS | sha256sum -c -

    L=/usr/local/lib/koto
    zstd -d $W -o koto-web
    sudo install -d $L
    sudo install -m 0755 koto-web $L/koto-web
    sudo rm -rf $L/web
    zstd -dc $S | sudo tar -x --no-same-owner -C $L    # the archive holds web/
    sudo systemctl restart koto                        # stops running VMs

`sudo pkill -x koto-web` instead of the last line restarts only koto-web. Or
point `--web-bin` / `--web-static` at your own build.

## What the daemon does

- After the gRPC listener is up it starts koto-web, and restarts it when it
  exits (backoff 1s doubling to 60s, reset after a minute of uptime). On
  SIGTERM it stops koto-web first (SIGTERM, SIGKILL after 3s); koto-web also
  has a parent-death signal, so it never outlives the daemon.
- koto-web authenticates as its own client identity `web`
  (`creds/client-web.{crt,key}`, `creds/token-web`, role admin), minted on
  first start like `koto pki client web` and re-minted when it stops being
  usable (expired or inside the renewal window, not in clients.allow,
  token not registered). A re-mint removes the replaced certificate from
  clients.allow. The token reaches koto-web in its environment, never argv.
- Login sessions persist in `<state>/web/sessions.json` (directory 0700), with
  the last use of each, at most about an hour old.
- koto-web's output goes to the daemon log (subsystem `web`), EXCEPT the
  one-time login code line (logged as `<redacted>`) and the pairing QR block
  (dropped). Neither reaches the journal, OTLP or the TUI log pane.

## Pairing a browser: `koto web pair`

    koto web pair            # QR code of <pair-url>#pair=<code>
    koto web pair --code     # the code itself, to type in

Scan it with the login screen of koto web, which opens on the camera, or with
the phone's camera app. Without a camera enter the address and the code there.
The login screen takes only a pair URL that is https (http on this machine) and
has no path.

Run it as the daemon's user (the account that owns the state dir and the
admin credentials). It talks to the daemon over `<state>/run/web-pair.sock`
(0600 in a 0700 directory; the daemon also checks the peer uid), the daemon
rotates koto-web's code (SIGHUP) and hands back what koto-web printed. The
QR (or code) goes to your terminal only, never to a file or the log; any
earlier code stops working. `--state DIR` picks a non-default state dir
(default `$KOTO_HOME`, else /var/lib/koto). Each request is an audit record
(`web_pair`).

## How long a login lasts

A login ends after 7 days without use. Every use starts the 7 days anew, and an
open page is a use all the time. So **a device you use stays logged in until you
log out**: on the device (Menu, Log out), or everywhere with
`koto web logout-all`. That includes a lost phone, so run it then.

Only a browser that proves both halves of its login (see "Guest ports" below)
counts. The cookie alone does not make a login last longer.

When koto cannot be reached (no network, Tailscale still connecting, koto
restarting) the page says "Can't reach koto, retrying" and goes on by itself. It
stays logged in. The login screen shows only when koto itself says that this
browser has no login.

## Logging every browser out: `koto web logout-all`

    koto web logout-all      # prints how many sessions there were

For a lost phone or a login you do not recognise. Every koto web session ends
at once, with its open pages, guest shells and videos, and a login code that
nobody used yet dies. A page that is still open goes to the login screen by
itself. Pair the browsers you keep again. It uses the same socket
and the same checks as `pair` (the daemon sends koto-web SIGUSR1) and is an
audit record (`web_logout_all`). If
koto-web does not confirm, the command fails and says so: treat the sessions
as still valid.

## Voice messages

Off until you run `koto voice install` ([voice.md](voice.md): size, speed, privacy).
Then holding the send button records a voice message, your own host turns it into
text, and the text is sent
([DESIGN.md](../clients/mygo/docs/DESIGN.md), "Voice messages"). The recording is
never stored. The browser allows the microphone on https or localhost only.

The daemon gives koto-web its voice socket in `KOTO_VOICE_SOCKET`. A koto-web that
you run yourself takes the same path with `-voice-socket`
(`/var/lib/koto/run/voice.sock`, for the daemon's own user only).

## Guest ports and the koto web hostname

Do not publish a guest port on the hostname browsers use for koto web, on any
port number. That covers a second `tailscale serve` on the same machine name,
and `http://localhost:<port>` in the browser that also uses koto web on
`localhost`. Give guest apps another name, for example their own tailnet node.

Browsers send a cookie to every port of a host, so a guest's page there still
receives your koto web cookie. A login therefore has two halves: the cookie, and
a secret the browser keeps for koto web's own address, port included.

- Protected: the cookie alone, or the secret alone, opens nothing. No chat, no
  file, no video, no shell, and it cannot log you out.
- Not protected: a guest page on the same hostname can delete or replace the
  cookie, which logs you out; pairing again brings you back. A cookie that it adds
  next to yours does nothing. Script running inside the koto web page itself
  could read the secret and act as you.

**After the update that brings this, every browser has to pair once more.** Old
logins have only the cookie and are dropped when koto-web starts. A browser that
blocks site storage stays logged in until the page is reloaded.
