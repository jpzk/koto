# Voice messages: the speech helper

A recording made in koto web is turned into text on the koto host itself. No
cloud service takes part, and no speech recognition of the browser or the phone.
The engine is [whisper.cpp](https://github.com/ggml-org/whisper.cpp) 1.9.5 with
the model Whisper base.en (q5_1). English only, at most 30 seconds.

It is **optional and off** until both files are there:

    /usr/local/lib/koto/voice/koto-voice               the helper, about 4 MB
    /usr/local/lib/koto/voice/ggml-base.en-q5_1.bin    the model, 60 MB

There is no installer for them yet. They must be regular files that everyone
may read (the helper: also execute), with exactly the sha256 in
`daemon/voice.sha256`, which is compiled into koto. Any other file counts as not
installed. The daemon says at its start whether voice messages are on, and if
not, why. After putting the files there, restart the daemon.

A daemon that runs from a clone can take another directory from
`KOTO_VOICE_DIR` (absolute path). The hashes have to match there too.

The host needs an x86-64 CPU with AVX2, FMA, F16C and BMI2. Without them voice
messages stay off.

## Build

    MODEL=1 voice/build.sh        writes dist-voice/

It needs podman or docker. The source archive, the base image, the compiler
packages and the model are pinned by sha256 and checked before use, and the
compile step has no network. The result has to match `daemon/voice.sha256`: the
same inputs give the same bytes. `PIN=1` prints a new hash instead of failing,
for a deliberate change of the source.

ggml can load shared libraries as backends. koto-voice has no such code: nothing
calls it, the linker drops it, and the build fails if a trace of it is left. (glibc
carries a `dlopen` of its own into every static program. Nothing calls that either,
and in the jail there is no library to open.)

## The path of a recording

1. koto web sends the samples to the daemon over a unix socket
   (`run/voice.sock` in the state directory, mode 0600, same uid only). It has no
   right to start programs.
2. The daemon starts one helper for the recording, in a jail, and writes the
   samples to its stdin. The helper loads the model, prints the text and ends.
3. The daemon removes control characters and sends the text back.

The recording and the text are kept in memory only. Neither is logged or written
to disk: the log has the length and the time it took.

### Socket

One request per connection, numbers are little endian.

    request   uint32 byte count, samples (16 kHz mono, signed 16 bit)
    reply     status byte, uint32 byte count, text (UTF-8, at most 16384 bytes)

Status: 0 ok (no text = nothing heard), 1 busy, 2 too long (over 960000 bytes),
3 failed, 4 not installed. A request with 0 samples only asks whether voice
messages are installed. One recording is worked on at a time; a second one gets
"busy" and is not queued. When the client goes away, the helper is stopped.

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
