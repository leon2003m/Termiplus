# Models in a workspace

The terminal image and the desktop image give a model what it needs to work in a workspace for the user. They contain:

- a manifest that says what the workspace is
- skills
- office tools

The desktop and the browser are exactly what Open Terminal ships. See [open-terminal-desktop-compat.md](open-terminal-desktop-compat.md). Termiplus adds no desktop automation and no browser automation of its own.

None of this is a security boundary. The model can read all of it and can change all of it. The boundaries are the container, the socket proxy and the firewall.

## Terms

| Term | Meaning |
|---|---|
| Termiplus | The product of this repository. It runs workspaces for Open WebUI |
| model | The AI that answers in the chat |
| user | The person who owns the workspace |
| container | The isolated process area in which a workspace runs |
| socket proxy | The Termiplus program that limits which Docker calls the gateway can make for a workspace |
| firewall | The Termiplus rules that limit the network traffic of a workspace |
| link | A symbolic link: a file name that points to another file |
| idle | Without activity for a set time |
| channel | A shared chat room in Open WebUI |
| ships | Includes in the product |
| Open WebUI | The web interface of the chat |
| Open Terminal | The upstream terminal server of another project. It provides the terminal, the desktop and the browser |
| workspace | The environment of a user. It runs in a container |
| manifest | The file `~/AGENTS.md`. It tells the model what the workspace is |
| skill | A folder with one skill file. It tells the model how to do one type of task |
| terminal image | The container image for a workspace without a desktop |
| desktop image | The container image for a workspace with a desktop. It has all the tools of the terminal image |
| persistent mode | Only `/home/user` stays when the container stops |
| sandbox mode | The workspace has no storage. The system deletes it when the chat goes idle |
| policy | The settings of a workspace. They come from the administrator |
| gateway | The termiplus service that sits between Open WebUI and the workspace |

## Manifest (`~/AGENTS.md`)

At every start, `image/agent/agent-setup` writes `/etc/termiplus/AGENTS.md`. It then links that file to `~/AGENTS.md`.

Open WebUI reads that file into every turn of a chat that uses the terminal. It reads up to 32 KB. The manifest states:

- the mode: persistent (only `/home/user` stays) or sandbox (the system deletes the workspace when the chat goes idle)
- whether sudo works
- whether the workspace has a desktop
- the rules (see the next list)
- the tools in the section Tools

The rules in the manifest are:

- Use the cheapest way first.
- Verify every action.
- Put files for the user in `~/outputs`.
- Ask before an action that you cannot undo or that affects the outside.
- Give logins, captchas and payments to the user.

The system never replaces a `~/AGENTS.md` that the user made as a regular file.

The command `tp-status` prints the manifest and live facts. The live facts are disk, memory, outputs, recordings and top processes.

The start script also adds a line to the tool description of Open Terminal. That line points the model at `~/AGENTS.md`.

## Skills

Open Terminal lists `~/.agents/skills/<name>/SKILL.md` at `/skills`. The program `agent-setup` links the skills of the image there. The skills of the image are in `/usr/share/termiplus/skills`. The program does not replace the own skills of the user.

| Skill | Image | Covers |
|---|---|---|
| `documents` | terminal | Convert, read and write Office files and PDFs. OCR. Search. Never overwrite originals |
| `handoff` | terminal | When to stop and ask. How to hand a step to the user |
| `desktop` | desktop | The desktop and the built-in browser of Open Terminal. Order: commands first, then browser tools, then screenshots and actions |

## Tools

The terminal image contains these tools:

- `pandoc`
- LibreOffice (headless `soffice`)
- `pdftotext` (poppler)
- `python3` with `openpyxl`, `python-docx` and Pillow
- `tesseract` (English and German)
- `recoll`
- all locales

The desktop image contains all of these tools. It also contains everything that the desktop tools and the browser tools of Open Terminal use. For the display, it contains `wmctrl`, `xdotool` and `xclip`.

## Policy settings

| Field | Effect |
|---|---|
| `locale` | Sets `LANG` in the workspace, for example `de_DE.UTF-8`. The default is `C.UTF-8`. |
| `keyboard` | Desktop only. The XKB layout, for example `de`. The system applies it with `setxkbmap` when the desktop starts. |
| `record` | Desktop only. Records the desktop at 2 fps in hourly `.mkv` files under `~/recordings`. The system deletes files that are older than 2 days. Use it to review what a model did. It uses disk space and some CPU. |

The gateway checks the values. It passes them as `OPEN_TERMINAL_LOCALE`, `OPEN_TERMINAL_KEYBOARD` and `OPEN_TERMINAL_RECORD`. `image/start` checks them again and unsets them.

Open Terminal starts the desktop on demand. It gives the desktop processes an environment without `OPEN_TERMINAL_*` variables. Therefore, `image/start` does these steps:

1. It writes the validated keyboard value and record value to `/etc/termiplus/desktop.conf`.
2. It rewrites that file at every start.

The `startxfce4` wrapper of the desktop image reads that file. Open Terminal runs the wrapper inside the display. The wrapper does these steps:

1. It sets the layout.
2. It starts `record-desktop` as a child of the session.

Therefore the recorder:

- exists only while the display exists
- ends when the display ends
- gives up after repeated ffmpeg failures, and the desktop is not affected
- refuses a symlinked `~/recordings`
- writes only to `~/recordings`

The system does not record the private display of the browser.

## Files for the user

The model writes results to `~/outputs`. The user downloads them from the terminal file browser of Open WebUI in the chat. In a sandbox, the user must download them before the chat goes idle.

## Limits

- The stop button of Open WebUI only ends the stream of the model. A command that already runs in the workspace keeps running. It runs until it ends or until the workspace goes idle.
- Channels get no terminal. In a shared chat, each message runs in the own workspace of the sender.
- Termiplus has no built-in function to send email. Do not give the model mail credentials that it must not use.
