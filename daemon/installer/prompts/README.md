# prompts/

Two files are the system prompt of every group. `composeSystemPrompt`
(daemon/prompt.go) puts it together on every turn, in this order: `global.md`,
`operator.md`, the group's own `groups/<g>/prompt.md`, the memory note.

- **`global.md` belongs to koto.** It documents the harness for the agents.
  It is built into the `koto` binary, and every `koto install` replaces
  `<state>/prompts/global.md` with that text, so do
  not edit the installed copy.
- **`operator.md` belongs to the operator.** Put your own rules, tone and style
  in `<state>/prompts/operator.md` (default `/var/lib/koto/prompts/operator.md`).
  It is optional, is not in this repository, and install never writes over it.
  A change applies from the next message on.

If install finds an edited `global.md`, it first saves it as
`global.md.backup-<time>`. Text you added before or after koto's text moves to a
new `operator.md`. If install cannot tell your text from koto's, or
`operator.md` exists already, it prints `ACTION NEEDED`: copy your text from the
backup into `operator.md` by hand. Until then it does not apply.

The files here reach a host only inside the binary: `make koto` copies them to
`daemon/installer/prompts/`, and `koto install` does not read this directory. For
a template of your own, put a file into `<state>/prompts/`.

Everything else in this directory is a fireable prompt template for the TUI's
`/prompt <name>` command:

- **TUI:** `/prompt <name>` resolves `prompts/<name>.md` here and sends that
  file's content verbatim as a message to the group in focus. The `.md`
  suffix is optional (`/prompt 9az` == `/prompt 9az.md`). `/prompt global` and
  `/prompt operator` are rejected: those are the system prompt files above.
- No subcommands, no daemon verb — `/prompt` is pure TUI-side composition
  over the existing `send` RPC.

This directory is mounted **read-only** into the `cs_tui` container at
`/koto-prompts`. Only files directly in it are usable — no subdirectories,
no `..` (same bare-filename rule as `scripts/`).
