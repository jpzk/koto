# Changelog

## Unreleased

### Security
- Guest kernel 7.3.11 (was 7.3.10). By the CVE records of kernel.org it fixes 180 CVEs that
  affect 7.3.10; many are in drivers the guest does not have.
- pi in the guest runs without its bundle, so the patched `minimatch` 11.0.33 is the one
  in use (CVE-2026-162207, CVE-2026-162208). The bundled copy could be made very slow
  or run out of memory by a crafted file pattern, inside the guest only. Every start
  of pi takes about 2 s more CPU time.
- koto web: the login cookie alone opens nothing any more. Browsers send it to
  every port of a hostname, so a guest's page on the same hostname received a
  full login. A login now also needs a secret that the browser keeps for koto
  web's own address.
  - **Every browser has to pair once more after this update** (`koto web pair`).
  - A guest port on the same hostname still receives the cookie and can log you
    out, so keep guest apps on another name. Script running in the koto web page
    itself could read the secret. See [docs/web.md](docs/web.md).
- A stream that is already open follows a change of its client's rights. Removing
  the token, the certificate or the role stops input to an open shell at once, and
  every open stream shows nothing more after 5 seconds at most. A log, inbox or
  state stream whose role now covers other groups ends, and the TUI opens it again
  with the new ones. See [docs/acl-and-auth.md](docs/acl-and-auth.md).
- `koto install` takes only signed files from a source tree. The system prompt
  `global.md` and the `/prompt` templates are built into the `koto` binary now.
  - A `fcassets/rootfs.img` in the tree is not installed any more, and install says
    so. One that the host already has stays. See [docs/images.md](docs/images.md)
    for what still uses it.
  - A symlink in place of an artifact stops the install before anything changes.
  - A template you edited in `<state>/prompts/` stays yours, as before.
- A key, token or certificate that koto writes again gets the mode of a new one
  (0600 for keys and tokens), also when the file had been opened up to others.
- `koto pki client` says when the name had a certificate before. The older one stays
  valid, and the output has the lines to delete from `clients.allow` to end that.
- `koto ctl mcp add --oauth-client-file` sends a client secret only to the
  authorization server it was registered at. **The file needs an `issuer` now**;
  without it `add` stops and names the one the MCP server uses.
- `koto ctl mcp add` on an existing connection keeps the stored credential only
  while the URL is on the same server. For another one it asks for a new credential.
- TUI: right after a switch to another conversation, the terminal pane takes no
  click and no `alt+→` until it shows the shell of that conversation. Before,
  what was typed then went to the shell shown before.
- koto web: a second `koto_web` cookie, set by a page on another port of the same
  hostname, no longer keeps a browser from logging in.
- koto web: a site that opens koto web in a window can no longer steer that window,
  so it cannot use up the tries of a pairing code by itself.

### Added
- Every release brings its own Fedora image, with all updates of the day it was built, as
  a signed asset of about 65 MB with a list of its packages. New groups start from it,
  also without a network, and nothing is pulled from Docker Hub for them. The package
  updates in the VM stay, for what came out after the release. See
  [docs/images.md](docs/images.md#the-fedora-image-of-a-release) (#328).
  - Groups that exist keep their system disk and installed packages over `koto update`.
    `koto image apply fedora <group>` or `--all` moves them. Before, a new default image
    gave a group without `image=` a fresh disk.
  - `koto update` from 1.20.0 and 1.21.0 works: the new `koto install` fetches the image.
- Groups on Fedora keep their packages up to date: `dnf upgrade` runs in the guest on a
  fresh system disk and then at a start when the last good run is older than a day. It
  runs in the background and turns work meanwhile. Without a network or with little space
  nothing changes. See [docs/images.md](docs/images.md#package-updates) (#321).
- `koto ctl config <group> -mode plan|confirm|yolo [-session S]` changes the mode of one
  session. The docs had such a command, but it did not exist (#319).
- koto web: change a session's mode (plan, confirm, yolo), on the phone and on the
  desktop. The message box always shows the mode; a tap on it, or on the mode in the
  session's panel, offers the modes the group's provider has. Yolo asks first. During a
  turn it says that the running work is stopped and begun again and that open approvals
  are denied. The mode shown changes once the daemon has confirmed it (#319).
- koto web on the phone: the Stats view shows groups, one card each however many
  sessions a group has. The card on top has the speed of all groups, the 5h and 7d
  limits once, the host's disk, the memory promised to VMs and how many groups run.
  A menu picks one group and shows it in full: sizes in GB, vCPUs, disk growth, what
  it costs the host, provider, model, network, sudo, and its goals, jobs, prompts and
  approvals. What is not known is left out (#320).
- The use of a group's root filesystem, which installed packages fill up. koto web
  shows it as "rootfs" in the usage panel and in the Stats view. `Resources` and
  `koto ctl resources` have the new fields `guest_root_total_bytes`,
  `guest_root_avail_bytes` and `guest_root_used_bytes`; an older daemon does not
  send them, and then there is no row (#320).
- koto web: a large photo or screenshot is made smaller on your device before it is
  sent, a phone photo to roughly a tenth. The attachment shows the size that goes,
  and "Original" sends that one picture in full. Location and camera data are removed
  both ways. Small pictures and animations go as they are (#306).
- koto web: images in the chat load as small previews, about 100 KB for a photo, so
  they show fast on a slow connection. Opening one loads the original, and the
  preview shows until it is there (#305).
  - The group's own VM makes the preview, the host decodes no image. The guest needs
    the new agent for it: until a group runs on the new image, originals load as
    before.
  - `ReadFileReq` has the new field `preview`. Old clients, daemons and guests go on
    working with new ones.
- koto web on the phone shows one group at a time (#303). The group's name is the title,
  a tap on it opens a menu of all groups with their status: pinned groups first, then by
  what happened last, groups with a stopped VM at the end. A dot says that another group
  waits for a decision. The search still covers all groups. The desktop keeps the tree.
- koto web: pin sessions and groups (#298, #303). Pinned sessions have a section above the
  groups on the desktop and come first in their group on the phone. Pin a session in its
  menu or sheet, a group in the phone's group menu (hold it, or its "more" button). The
  daemon keeps the pins, so they are the same on every device. An older daemon offers none.
- New rpc `Pin` (verb `pin`, denied to roles until `acl.json` grants it) and the fields
  `pin`, `session_pins` and `can_pin` of `GroupInfo` ([docs/protocol.md](docs/protocol.md)).
- Voice messages in koto web (#275). Hold the send button, talk, let go: your own
  host turns it into text, and the text is sent like a typed prompt. English, up to
  2 minutes. See [docs/voice.md](docs/voice.md).
  - A recording over 30 seconds is cut at pauses and turned into text while you still
    talk. It is one bubble and one message: all of the text, or one error with Retry
    and Cancel. A network that is away or a busy host is tried again by itself (#304).
  - The sound goes to the host as Opus, a tenth of the size. koto web brings its own
    encoder (libopus 1.6.1), and only the helper decodes it, in its jail (#304).
  - **Off until you run `koto voice install`**, which downloads 60 MB from the signed
    release: the speech helper (whisper.cpp 1.9.6) and its model. `koto voice remove`
    deletes them. Both work while the daemon runs, then reload koto web. `koto update`
    renews the files where they are installed, `koto uninstall` removes them.
  - It needs x86-64 with AVX2. Without it nothing is downloaded.
  - Slide left to cancel, up to lock and talk hands free. It stops after 2 minutes
    and waits for Send or Cancel. A finger the system takes away, a second finger or a page that goes
    to the background sends nothing. What you typed stays in the box.
  - The attach menu has no entry for it: the send button is the one place (#302).
  - No speech recognition of the device or browser and no cloud service. The helper
    runs in a jail without network, files or environment. The sound is in memory only
    and is never stored or logged.
  - The native build has no microphone yet.
- Releases carry the speech helper, its model and their licence texts, as `# voice:`
  and `# voice-licenses:` lines of the signed SHA256SUMS. The build stops when a file
  is not the one in `daemon/voice.sha256`. The SBOM lists whisper.cpp, the model and
  the static glibc, libstdc++ and libgcc (#275).
- koto web: attach a video to a prompt: mp4, mov or webm, up to 100 MiB, picked or
  dropped on the page. The box shows a preview, the upload its progress and Cancel;
  text can still be sent meanwhile. The video plays in the chat, also after a
  reload, and the agent gets the path of the file in its workspace (#284).
  - Location, camera data and extra tracks are removed in the browser, before
    anything is sent. A file whose structure is not known completely is refused.
  - It needs this version of the daemon, of koto-web and of the guest image. An
    older one says that it cannot take videos.
  - On the page a picture can now be dropped too.
- koto web: clear a session, on the phone and on the desktop, from the same menu as
  "Delete session". A dialog asks first. The agent forgets the conversation and the
  messages are gone; the session stays in the list with its name and mode, and so do
  the files and the other sessions. It works for default sessions and for main too.
  A running turn, an open decision or a goal has to end first (#307).
  - `Clear` has a new field, `keep_listed`, that leaves the session on the group's
    list. With an older daemon koto-web makes the session again after the clear.
- koto web on the phone: the line under the message box shows the CPU, memory and
  disk of the group next to the context. Old values say "old", unknown ones are left
  out, and the numbers are only asked for while the chat is on the screen (#285).
- koto web: scrolled up in a chat, a round button with a down arrow goes back to the
  end, and the chat follows new messages again. A dot marks that something new came
  in below. The keyboard stays as it is (#286).
- koto web: a picture you sent stays in the chat after a reload and shows in your
  other clients too, loaded from the group's workspace. If the file is gone there is
  one line that says so (#283).
  - `ReadFile` serves these pictures now, and nothing else in `.cs`. The guest needs
    the new agent for it: until a group runs on the new image, the line shows instead.
- koto web: the inbox filters by type and severity too, not only by group. The
  filters combine and each choice shows its count. Hidden decisions are always
  counted, "Clear" takes only the notes shown, and on the phone severity and
  group are behind a filter button.
- koto web on the phone: the inbox is a list of compact rows that you swipe. A note
  goes left to be dismissed, with 5 seconds to undo it, and right to open its
  session. A swipe never answers a decision, it only shows the buttons. A tap opens
  the whole text, and every swipe has a button too. The desktop keeps its cards.
- koto web: zoom an open image. Pinch it, move it with one finger, or double tap
  for a closer look; the header has + / - / fit buttons. A new image starts at
  fit. While an image is open a pinch leaves the zoom of the app alone (#276).
- The native build of the koto web client talks to a real koto-web: address and
  pairing code, or the pasted pairing link, then login, reconnect and logout as in
  the browser. It ran over made-up data before; that now needs `-mock`.
  - https only. The login is kept in the platform's protected store, or in memory
    where there is none, and it goes to the paired address alone.
  - Scanning the QR code, taking photos, videos and the location are not there
    yet. There is no APK yet. koto-web itself did not change.
- koto web shows the prompts that wait. While a turn runs, what the scheduler, a
  job, another agent or another client queued in the open session stands between
  the chat and the message box, in the order it will run. A tap shows all of a
  prompt, and the tree has the count, on folded rows too.
  - An image sent while a turn runs is queued instead of refused. Text still
    steers; when too many steers wait already, it is queued too.
  - "Send now" cuts the running turn and sends exactly the prompt you tapped.
  - A message the daemon refuses comes back into the message box, with its image.
  - New RPC `Queue`, allowed to whoever has `history` on the group. No new grant
    is needed. With an older daemon there is no list and everything else works.
- `<state>/prompts/operator.md`: the operator's own system prompt for all groups,
  sent after `global.md`. Optional, and install never writes over it.
  - `global.md` belongs to koto now and every `koto install` refreshes it. Before,
    one edit kept its old text through every later upgrade.
  - **Check once** after the upgrade if you edited `global.md`: install saves your
    version as `global.md.backup-<time>` and moves your additions to
    `operator.md`. When it cannot tell your text from koto's it prints
    `ACTION NEEDED`, and you copy your text over by hand.
  - A `/prompt` template named `operator.md` has to be renamed.
- `global.md` tells agents how to show images and videos in the chat.
- koto web hardening. `koto web logout-all` drops every browser session. The end
  of a login (logout, expiry, eviction, logout-all) closes its open sockets,
  videos and files. `/file`, `/video` and `/ws` refuse requests from other
  origins, a guest port on the same hostname included. Notes say whether the
  agent or koto sent them, and a guest cannot push out a daemon notice.
  Approval text spells out hidden characters and marks line breaks.
- Decisions from any session. `cs-ask` (ctl `ask`) works in the default
  chat, named sessions and goal turns, not only goal work turns.
  - The decision stays in the operator inbox when the asking turn ends. A
    chat session then gets the answer as a new turn
    (`[koto] decision answered: <q> -> <a>`); a goal gets it as a
    `decision` steer for the next iteration. Goal asks are no longer
    cancelled at turn end.
  - Answers are routed by ask: every ask line in `ctl.out` carries the
    asker's nonce, so concurrent `cs-ask` calls in one group never read each
    other's answer. `cs-ask` exit 4 = still pending (turn ended first).
  - Up to 4 open decisions per session; asking the same question again
    re-attaches to the open one.
  - TUI: an ask no longer locks the prompt; esc puts it aside (alt+a or
    the inbox answers it). koto web: ask cards take a typed answer.
- Confirm-mode goals. `goal_set` takes `mode` (`yolo` default, or `confirm`).
  The same option is `koto ctl goal set -mode` and `/goals set mode=confirm`.
  - A goal set from a confirm or plan session is always confirm.
  - Tool calls wait as approval cards in the goal session, answered oldest
    first (`i/N`). There is no auto-deny by default
    (`KOTO_GOAL_APPROVAL_TIMEOUT`), and the turn clocks are paused while a
    card waits.
  - `goal_status` reports `waiting_confirm` / `pending`, and the goal view
    shows "waiting for confirmation (N)".
- Goal steering.
  - Allow+message (`a`) joins Deny+message (`m`) on approval cards.
  - Messages on goal approvals, decision answers and `/steer <text>`
    (`koto ctl goal steer`, operator-only `GoalSteer` RPC) go into a
    host-held steering log.
  - Every later iteration reads that log as `OPERATOR STEER (authoritative)`.
  - Workers ask the operator a decision with `cs-ask` (ctl `ask`), shown as
    "waiting for decision".
  - See [docs/groups-goals-schedules.md](docs/groups-goals-schedules.md).
- OCI images for groups: `koto image add|ls|inspect|rm|gc|update|apply|rollback`,
  `koto spawn <g> --image <name>` and the per-group `image=` config key (catalog
  names only, pinned by digest). Image groups boot one read-only ext4 drive per
  OCI layer (shared host-wide, cached by diff_id, mode 0444), a read-only
  `tools.img` derived from the shipped `rootfs.img`, a per-group `sys.img`
  overlay upper and the unchanged `/workspace` disk. `apply` archives
  `sys.img` and runs `/workspace/.koto/provision.sh` once per new base;
  `rollback` restores the previous digest and its `sys.img`. Images are
  limited to 12 layers (firecracker device budget). No age gate; age is
  logged. Groups without `image=` boot exactly as before. See
  [docs/images.md](docs/images.md).
- fcjail: the read-only bind remount keeps the locked nosuid/nodev/noexec/atime
  flags of the source mount (EPERM inside the user namespace otherwise).
- koto web reports how it runs on real devices: time per frame, opening sessions,
  start, reconnects, memory, and errors and crashes with their stack. They go to
  your own daemon and from there only into the OpenTelemetry export you configured.
  No prompts, names, files, addresses or texts of errors are in it. Switch it off
  with `KOTO_CLIENT_TELEMETRY=0`. Every metric and log is in
  [docs/client-telemetry.md](docs/client-telemetry.md) (#288).

### Changed
- The guest image ships claude-code 2.1.358, codex 0.180.0, pi 1.12.0 and tmux 3.8b (#321).
- koto web: a login ends after 7 days without use, not 7 days after pairing. A
  device in use stays logged in until you log out there or run
  `koto web logout-all`, so run that for a lost phone. The cookie alone does not
  make a login last longer. See [docs/web.md](docs/web.md).
- koto web: the session tree starts folded, so a fresh browser lists the groups
  only. What you open stays open over reloads, and a folded row still shows the
  most urgent status below it. Folds saved by an older version are not taken over.
- koto web: background jobs are hidden for now, as rows, counts and statuses. The
  warnings before a VM restart and a session delete still name running ones.

### Fixed
- koto web: two session switches right after each other no longer leave the chat
  dead, with no message arriving until the next switch or reconnect (#293).
- koto web: opening the page again no longer compiles the whole app each time. The
  progress bar shows only when something is really downloaded (#289).
- koto web: long conversations no longer slow the client down (#272). Every frame
  built and laid out the whole chat, also what was far off the screen. Now only
  the messages near the screen are built, and a message is parsed again only when
  its text changes. The chat still follows its end, and holds its place when you
  have scrolled up. Opening a tool fold at the end keeps the fold in place.
- koto web: the chat stays smooth while a long answer streams in and in a fast
  scroll (#287). Each new word made the client parse and lay out the whole answer
  again, so a long code block or paragraph got slower with every line. Now only
  the new part is, and the phone builds only the parts of a long message near the
  screen. What is shown, linked and copied is the same.
- koto web, Stats view: live while it is open. Every group has a card, opened
  before or not. "Fleet" is the current speed and falls back to 0; it used to
  stick at the highest value ever seen. Numbers without a new value for 15 s, or
  from before a lost connection, are marked "old". The context fill follows a
  running turn.
- Jobs that a VM restart killed show as orphaned again, not as running. The sweep
  at boot failed on every job without a word (since the no-symlink file helpers).
  Needs the new guest.img.
- koto web: a lost connection does not show the login screen any more. Opened
  without a network, or while koto restarts, the page took the error for a logout
  and asked for a new pairing although the login was still valid. It now says
  "Can't reach koto, retrying" and goes on by itself; a pairing link opened then
  is kept until koto answers.
- `koto update` and install.sh update an installed web client too (#264). Before,
  koto web kept showing the old UI after an update.
  - Both web assets are checked against the signed SHA256SUMS. Binary and static
    files are replaced together, and a failure puts the old pair back.
  - Hosts without a web client download nothing extra. Files set with
    `--web-bin` / `--web-static` are not touched.
  - **One-time step** when updating from 1.19.0 or older with a web client
    installed: `koto update` still runs the old installer, which leaves the web
    client out. Run the command `koto install` prints at the end, once:
    `koto update --version <new version> --reinstall`. `--reinstall` is new.
  - docs/web.md: the static archive unpacks into `/usr/local/lib/koto`, not
    `/usr/local/lib/koto/web`.
- Stop/interrupt ends a running turn in a small, busy guest too. The script that
  signals the worker started `sed` and `cut` for every process in the guest and
  never got done inside the 15 s limit; it now starts nothing per process,
  recovers a worker that a cut-off attempt left stopped, and never runs twice at
  once for one session.

### Follow-up
- Build `tools.img` in the release pipeline instead of deriving it on each host.
