# Voice messages: the speech helper

A recording made in koto web is turned into text on the koto host itself. No
cloud service takes part, and no speech recognition of the browser or the phone.
The engine is [whisper.cpp](https://github.com/ggml-org/whisper.cpp) 1.9.5 with
the model Whisper base.en (q5_1). English only, at most 2 minutes.

It is **optional and off** until you install it.

## Turn it on

    koto voice install

Run it as your normal user; it asks for sudo where it must. It downloads about
60 MB from the release of the installed koto and puts three files into
`/usr/local/lib/koto/voice`, owned by root:

    koto-voice               the helper, about 4 MB, with whisper.cpp and an Opus decoder
    ggml-base.en-q5_1.bin    the model, 60 MB
    LICENSES.txt             the licences of both

The daemon and the groups keep running. **Reload koto web in the browser**: holding
the send button now records. Until then, and on a host without the files, that
button works as before and nothing offers voice messages.

    koto voice remove        deletes them, reload koto web afterwards

- `koto update` renews the files where they are installed, together with koto,
  and does not download them again when they did not change. `koto uninstall`
  removes them.
- On other hosts nothing is ever downloaded for this.
- **Once, when coming from a version without `koto voice`:** nothing to do, there is
  nothing installed. An update that leaves files behind that the new koto does not
  accept says so and names the command.
- A development build has no release of its own: `koto voice install --version X`
  takes the files of release X, if they are the ones this build knows.

**What it needs:** x86-64 with AVX2, FMA, F16C and BMI2 (most CPUs since 2013).
Without them the command says so and downloads nothing. While it works on a
recording the helper takes about 150 MB of memory.

**How long it takes:** a piece of sound costs the same work whether it is 2 or 30
seconds long, 8 to 25 seconds of CPU time, on several cores at once, at low priority.
See "Measured" below. One piece is worked on at a time, and after 80 seconds the
daemon gives up on it.

## Longer than 30 seconds

Whisper works on 30 seconds at a time, and could lose whole sentences when a longer
recording was given to it in one go. So the browser cuts the recording, and the host
still takes at most 30 seconds.

- A recording under 30 seconds stays in one piece. A longer one is cut into pieces of
  25 to 30 seconds, in the longest pause there is after 25 seconds. Somebody who does
  not pause is cut where it is quietest. No sound is lost or sent in two pieces.
- Each piece is turned into text as soon as it is cut, while you go on talking. After
  Send only the rest is left to do. The texts are joined in order and sent as **one**
  message.
- At 2 minutes the recording stops. It is **not sent**: Send and Cancel are offered.
- When the network is away or the host is busy, a piece waits in the browser's memory
  and is tried again, with growing pauses, for up to 3 minutes after Send. A piece
  whose answer got lost is sent again, its text appears once.
- If a piece has no text in the end, nothing is sent. The bubble says so and keeps the
  sound: Retry does what is missing, Cancel forgets it. Reloading the page forgets it
  too.
- koto-web takes 12 pieces a minute from a login. 2 minutes of talk are 4 or 5.

## On the network

Plain samples are 32 kB a second: 960 kB for 30 seconds, and 2 minutes do not keep up
with the talking below about 260 kbit/s. So the sound goes as **Opus**, 24 kbit/s, which
is about 90 kB for 30 seconds.

- **koto web brings its own encoder**, libopus 1.6.1 as a WebAssembly file of 277 kB (141
  kB gzipped). It runs on the device, in a worker, and is loaded when the first recording
  begins. The browser's own encoder is not used: what it makes is up to each browser, and
  Safari does not say whether it takes Opus at 16 kHz.
- If that file cannot be loaded, samples are sent, and so they are to an older koto-web:
  koto web asks the host first. Nothing else changes then, but a slow uplink takes long.
- A piece is levelled as a whole and then coded, so after Send the last piece, at most 30
  seconds, still has to be coded.
- **Only the helper decodes it, in its jail.** koto-web and the daemon look at the size
  and pass it on. The helper takes bare packets of one kind (mono, 20 ms), at most 1501
  of them, and never makes more than 30 seconds of sound, whatever the input says. A
  recording with anything odd in it is refused as a whole.
- `voice/test.sh` gives the decoder cut, damaged and random recordings, with the address
  and undefined behaviour sanitizers on, and checks that the test notices a decoder
  without its limits.
- `node clients/mygo/web/opusenc_test.mjs` runs the worker and the wasm file as the
  browser gets them, without a browser.

## What is checked

`koto voice install` runs the `install.sh` that is built into koto, as `koto update`
does. Before anything is changed:

1. The release's `SHA256SUMS` has a good signature by the pinned key and is for this
   version.
2. It has exactly the two `# voice:` lines of that version, and both downloads match.
3. The unpacked files are regular files with the sha256 in `daemon/voice.sha256`,
   which is compiled into koto.

Root then copies them next to the target, they are hashed once more, and the whole
directory is exchanged. If a step fails, the old files stay. A release without the
`# voice:` lines installs as before, and voice messages say that it has none.

A helper or model with any other hash is never run: it counts as not installed. The
daemon says at its start whether voice messages are on, and if not, why.

A daemon that runs from a clone can take another directory from `KOTO_VOICE_DIR`
(absolute path). The files have to be the same ones there.

## Privacy

- The sound goes from the browser to your koto-web and from there to the daemon on
  the same host. Nothing else gets it.
- **While you still talk**, the pieces of a recording over 30 seconds go to the host.
  When you cancel, those that went have been there and were turned into text. Both are
  dropped, and nothing is sent to the group.
- Recording and text are in memory only. Neither is logged or written to disk; the
  log has the length and the time it took.
- The text is then an ordinary prompt: it is in the chat, and the model provider of
  the group gets it like anything you type.

## What is not covered

- Languages other than English, more than 2 minutes, playback.
- arm64, and CPUs without AVX2.
- The native client has no microphone yet.
- Whisper can write words that nobody said, mostly for noise. The text is sent when
  you let go: read what was sent, as the bubble in the chat shows it.
- **Advisories:** no scanner reports for whisper.cpp, libopus or for the glibc, libstdc++ and
  libgcc that are linked into the helper, although the release's SBOM lists them. The
  maintainers have to follow those by hand.

## Measured

On the 8-core x86-64 machine koto is developed on, other work running at the same
time, with an 11 second recording of a speech from 1961 (`samples/jfk.wav` of
whisper.cpp). All words were right each time.

- The daemon as a service, the recording given to its socket: 13.7, 14.6 and 15.8 s
  at a load of about 5.7.
- The whole way, in headless Chromium with the clip as its microphone: 30.8 s from
  letting go of the button to the prompt in the daemon, at a load of 12.6 to 14.4.

A free machine is faster. The end to end run is repeatable, see "Voice" in
`clients/mygo/e2e/run.sh`:

    E2E_ONLY=voice KOTO_VOICE_DIR=<dir with both files> KOTO_VOICE_CLIP=<16 kHz mono wav> \
      clients/mygo/e2e/run.sh

**The coding.** 49 clips of public and synthetic speech, 1377 words, through the real
helper: 192 words wrong with samples (13.9 %), 196 with Opus of 24 kbit/s (14.2 %), 196
with 32 kbit/s, 197 with 16 kbit/s. Which clips were worse and which were better changed
from one to the next, so this is close to noise. 24 kbit/s make 88 kB of 30 seconds,
samples 960 kB. koto web's encoder gives byte for byte the file that was measured here
(checked with one clip of 11 seconds). In headless Chromium 157 on a desktop it codes 15 to
17 times faster than one talks. Phones and other browsers were not tried.

**Two minutes with the real model.** Read sentences of a public set (FLEURS), joined to 119
seconds and cut by the client's own code into 4 pieces (three of 29 and one of 30 seconds), one
after the other through the real helper, outside of its jail and without a network. After the
last of them is only the noise of the room, which the client leaves out. No sentence of the
10 texts was lost.

- As samples: 224 of 243 words as written, 6 to 7 seconds for a piece. The text is whole
  6 seconds after Send.
- As Opus of 24 kbit/s: 225 of 243 words, 6 to 8 seconds for a piece, 6 seconds after Send.
- The times depend on how busy the machine is: under load a piece took up to 29 seconds and
  the text was whole 36 seconds after Send. A number in digits counts as a word that is not
  as written.

**The size of the pieces.** The wait after Send for 2 minutes of talk, with the client's
own code against koto-web's `/voice`, on made-up networks with fixed seeds, a made-up
clock and an engine that takes 12 seconds for a piece. Seconds, for pieces of 10 / 20 /
30 seconds; the worst of four seeds:

- Wi-Fi: Opus 34 / 12 / 12, samples 36 / 12 / 12
- 256 kbit/s up, 300 ms: Opus 49 / 14 / 15, samples 158 / 94 / 79
- 128 kbit/s up, 300 ms: Opus 61 / 16 / 18, samples 278 / 214 / 199
- 64 kbit/s up, 300 ms: Opus 84 / 20 / 24, samples 518 / an error / an error
- the connection drops twice: Opus 44 / 13 / 15
- 20 seconds offline: Opus 84 / 29 / 29
- two answers get lost: Opus 69 / 20 / 27
- an engine that takes 45 seconds: Opus 437 / 175 / 94
- a host busy with somebody else for 40 to 140 seconds: Opus 170 / 90 / 66

10 seconds are too short: the engine takes as long for them as for 30, and cannot keep
up. On a slow or busy host pieces of 30 wait less than pieces of 20. At 64 kbit/s and 300 ms
one try of a 20 second piece took 20 to 24 seconds, longer than it takes to say it, so a
piece has at least 25. Cuts between 25 and 30 seconds were not measured here. In each case
all of the text came, in order and once, or one error, after which Retry brought all of
it. To repeat it, in `clients/mygo/bridge`:

    GOWORK=$PWD/voicelink.work go test -tags voicelink -run TestVoicePiecesOnNetworks -v .

## Under systemd

Tried: `koto.service` as `koto install` writes it (with the koto web line that its
comment shows), started by systemd 259 as an ordinary user, in a container without
network. The unit's limits were in force: its seccomp filters, its four capabilities,
its namespaces, the read-only file system. The daemon put the helper into its jail and
the text was right. Files that were taken away and put back while it ran were noticed
without a restart.

**Not proven:**

- An installed host. The container had koto's files put in place by hand, and more
  rights around the unit than a host gives. `sudo` and the signed release were only
  tried in tests, with a test key.
- Distributions that restrict user namespaces further (AppArmor on Ubuntu 23.10 and
  later), and other versions of systemd. The jail needs the same rights as the jail of
  the microVMs, so where those start it should start as well.
- Running next to microVMs: none ran in the container.

## Build

    make voice                    helper and model into dist-voice/
    MODEL=1 voice/build.sh DIR    the same without make

It needs podman or docker and about 1 GB of free space. The source archives, the base
image, the compiler packages and the model are pinned by sha256 and checked before
use, and the compile step has no network. Of libopus 1.6.1 only the decoder is linked. The result has to match
`daemon/voice.sha256`: the same inputs give the same bytes. `make voice` never
accepts others. `PIN=1 voice/build.sh` prints a new hash instead of failing, for a
deliberate change of the source.

The encoder that koto web ships is `clients/mygo/web/opusenc.wasm`. It is committed, so
that a build of the web client needs no C compiler. `voice/encoder.sh` builds it again from
pinned inputs, without a network, and fails if a byte differs; `PIN=1` writes it, for a
deliberate change.

Fedora moves old packages off its mirrors. Keep `.voicecache/` of a release build:
without those 34 packages the build stops, it never takes others.

ggml can load shared libraries as backends. koto-voice has no such code: nothing
calls it, the linker drops it, and the build fails if a trace of it is left. (glibc
carries a `dlopen` of its own into every static program. Nothing calls that either,
and in the jail there is no library to open.)

## Release

`make dist` runs `make voice` and adds three assets:

    koto-voice_<ver>_x86_64.zst      "# voice:" line
    koto-voice-model_<ver>.zst       "# voice:" line
    koto-voice-licenses_<ver>.txt    "# voice-licenses:" line

The lines are comments of the signed `SHA256SUMS`, as `# web:` is, because older
installers refuse an asset they do not know. `make dist`, `make release-draft` and
`make release` run `voice/release.sh check`: a missing, extra or wrong line, or an
asset that does not unpack to the bytes in `daemon/voice.sha256`, stops the release.

The licence texts are `daemon/voice-licenses.txt`. glibc is LGPL and linked
statically, so they say where its source is and that `voice/build.sh` with the
pinned inputs links the helper again with another one.

## The path of a recording

1. koto web sends the recording to the daemon over a unix socket
   (`run/voice.sock` in the state directory, mode 0600, same uid only). It has no
   right to start programs.
2. The daemon starts one helper for the recording, in a jail, and writes the
   recording to its stdin, behind a byte that says samples or Opus. The helper loads
   the model, prints the text and ends.
3. The daemon removes control characters and sends the text back.

The recording and the text are kept in memory only. Neither is logged or written
to disk: the log has the length and the time it took.

### Socket

One request per connection, numbers are little endian.

    request   uint32 byte count, samples (16 kHz mono, signed 16 bit); with the
              highest bit of the count set, Opus packets, each a uint16 byte count
              and that many bytes
    reply     status byte, uint32 byte count, text (UTF-8, at most 16384 bytes)

Status: 0 ok (no text = nothing heard), 1 busy, 2 too long (over 960000 bytes),
3 failed, 4 not installed. A request with 0 samples only asks whether voice
messages are installed. One recording is worked on at a time; a second one gets
"busy" and is not queued. A daemon from before Opus takes the bit for a size and says 2:
koto-web then has the browser send samples. When the client goes away, the helper is stopped.

### Jail

Built like the jail of the VMs (`daemon/fcjail.go`), in `daemon/voicejail.go`:

- user, mount, pid, network, ipc, uts and cgroup namespaces of its own. There
  is no network interface but a loopback that is down.
- a read-only root with two files in it, the helper and the model. No `/proc`,
  `/dev` or `/sys`. Both files are hashed again inside, right before the start.
- a uid of its own, no groups, no capabilities, no_new_privs, a seccomp filter,
  an empty environment, no descriptors but the standard three.
- limits: 768 MB of address space, 120 s of CPU time, 8 processes and threads,
  80 s of wall time, no files written.

A helper that crashes, hangs or prints too much gives "failed". The daemon goes
on, and the next recording works.
