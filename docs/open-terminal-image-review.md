# Open Terminal standard-image comparison

Note: The image now pins Open Terminal **0.19.4**. This review compares only the official **0.16.0** image. It was not repeated for 0.19.4. For 0.19.4, we checked only three items, from source: the Python dependencies (no change from 0.18.9), the `image/Dockerfile` environment (agents off, session cap) and the Desktop router schema names.

This document compares the Termiplus desktop image with the official Open Terminal image. It lists what the Termiplus image includes and where it differs on purpose.

Reviewed 2026-11-04 against the official **v0.16.0** image. This version matches the server version that `image/Dockerfile` pins. The current branch of the upstream checkout already differs from the v0.16.0 release. The release tag is the comparison baseline.

Sources: [official Dockerfile](https://github.com/open-webui/open-terminal/blob/v0.16.0/Dockerfile),
[Python requirements](https://github.com/open-webui/open-terminal/blob/v0.16.0/pyproject.toml),
[entrypoint](https://github.com/open-webui/open-terminal/blob/v0.16.0/entrypoint.sh).
The review read these files for comparison only. The review did not copy any upstream implementation.

The comparison looks up commands and Python modules in the rebuilt Termiplus desktop image. It does this separately for two Python interpreters: the user interpreter (/opt/workspace/bin/python, on the PATH of the user) and the server interpreter (in the venv /opt/open-terminal, outside the PATH of the user). The server interpreter is isolated: packages that a user or model installs do not change it. A package that is present is not a full functional test.

## Terms

| Term | Meaning |
| --- | --- |
| Termiplus | This project. It runs one isolated Open Terminal container for each user |
| Open Terminal | The upstream terminal server. It provides the native tools and the native API |
| Open WebUI | The upstream web interface that users and models use |
| standard image | The official Open Terminal container image |
| desktop image | The Termiplus container image with the desktop |
| workspace | The environment of one user. It runs in a container |
| gateway | The Termiplus service between Open WebUI and the workspace containers |
| socket proxy | The Termiplus service (sockproxy) between the gateway and the Docker socket. It refuses every Docker call that it does not allow |
| Sysbox | The container runtime for the desktop image. It lets a container run its own inner Docker daemon |
| policy | A named set of settings for a workspace. Two policies ship with Termiplus |
| native | Provided by Open Terminal or Open WebUI. Termiplus does not provide it |
| Desktop | The shared XFCE desktop of a workspace |
| Browser | The native Browser tab of a chat |
| PID 1 | The first process of a container |
| Tini | A small program that runs as PID 1. It removes finished child processes |
| profile lease | A lock that Open Terminal holds while it manages a Chromium profile |
| singleton links | The files that Chromium creates in its profile to mark it as in use |
| smoke test | A short test that starts the desktop image and checks its main functions |
| vision | The ability of a model to read images |
| X11 key | A key name that the X11 window system knows |
| partial-batch progress | The report of the actions that finished before a batch of Desktop actions stopped with an error |
| xdotool | A Linux program that sends mouse and keyboard input to the X11 window system. Open Terminal uses it for Desktop actions |
| TigerVNC | The VNC server of the Desktop. VNC is a protocol that sends the screen of a desktop and the input of a user |
| pointer synchronization | The wait of xdotool until the mouse pointer reaches the requested position |
| Reasoning | A setting of the model in Open WebUI. On means that the model thinks in a separate reasoning step before it answers. Off means that it does not |
| cap_setgid | A Linux capability. It lets a process change its group ID |
| mimeapps.list | The file that sets the default application for each file type. The text below calls it the MIME file |

## Restored in this change

The earlier migration to the native Open Terminal transport (native Desktop and Browser) removed the Termiplus desktop applications and branding. This change restores them. The complete image has these items:

- Dolphin as folder handler
- Chromium as its only browser
- Kate
- LibreOffice
- the app dock
- matching dark Qt and GTK themes
- the Termiplus wallpaper

Native TigerVNC and audio remain.

Both shipped workspace policies now enable Desktop and Browser under Sysbox. The only choice for the user is persistent or temporary storage.

## Standard-image tools included

| Area | Standard-image feature | Termiplus implementation |
| --- | --- | --- |
| Python | Scientific analysis and charts | NumPy, pandas, SciPy, scikit-learn, Matplotlib, Seaborn and Plotly in `/opt/workspace`, on the user PATH. |
| Python | Web, data and document helpers | Requests, BeautifulSoup, lxml, SQLAlchemy, psycopg2, PyYAML, TOML, jsonlines, tqdm, Rich, openpyxl, WeasyPrint, python-docx, python-pptx, pypdf and csvkit. |
| Notebooks | Interactive Python | Jupyter, IPython, nbclient and ipykernel. The `python3` kernel of the native server explicitly starts `/opt/workspace/bin/python`. The kernel shares the libraries of the user. It does not change the API server venv. |
| Documents | Office, PDF, media and typesetting | LibreOffice with GTK desktop integration, Pandoc, Poppler, FFmpeg, base LaTeX, Caladea and Carlito fonts. |
| Docker | CLI, Compose, Buildx and daemon | Preinstalled Debian packages. The existing Sysbox startup starts the inner daemon. The Docker socket of the host stays inaccessible. |
| Development | Build and scripting | GCC/build-essential, Make, CMake, Python, Node, npm, Perl, Ruby and Lua. Debian supplies Python and Node. The upstream image uses a bootstrap for Python 3.12 and Node 22. |
| Utilities | Session, system and network tools | tmux, screen, btop (instead of htop), strace, sysstat, net-tools, netcat, socat, telnet, man, xmlstarlet, zstd, 7-Zip, full Vim and gawk, alongside the existing Git, SSH, rsync, jq and archive tools. |
| Lifecycle | Process reaping | Tini is PID 1. At startup, the image releases only the abandoned singleton links of Chromium that Open Terminal manages. It does this while it holds the native profile lease. It keeps active profiles and unmanaged profiles. |

## Desktop choices (2026-11-05)

Chromium is the only browser. It is also the default handler for HTTP and HTTPS. The image intentionally omits Ristretto and ImageMagick. Pillow and the browser still handle images. btop replaces htop. LibreOffice, Dolphin, Kate and XFCE Terminal remain.

The startup migration does these steps:

- It repairs stale app launchers in saved homes.
- It hides the entries for mail, the TeX documentation GUI and logout.
- It removes the XFCE logout and lock shortcuts.
- It removes the session actions of the panel.

The workspace controls of Termiplus start and stop the workspace. Therefore the desktop must not offer a way to log out or lock the session. These changes remove those ways. This is a UI guard. Users keep sudo inside their workspace.

A saved shortcut file can be partial. In this case, the startup adds explicit overrides for the inherited logout, lock and mail bindings. A MIME file, panel file or shortcut file can be invalid. The startup runs each time the Desktop starts, before the XFCE settings daemon starts. If a file is invalid, the startup keeps the file as a backup with a unique name `.invalid-*`. Then it replaces the file with valid defaults. The smoke tests check both recovery and repeat startup. They also check that unrelated personal settings stay.

The model must also have system instructions that know the Desktop. A saved model prompt can describe only terminal tools. Then the prompt can contradict the available native Desktop tools. This is true even when the vision capability of the model is enabled.

## Deliberate architecture differences

- Termiplus runs one isolated container for each user and workspace (or for each user and chat). It does not enable the shared-container multi-user mode of the upstream image. Therefore this deployment does not need the `cap_setgid` server setup of the multi-user mode.
- The host firewall, the DNS forwarder and the Docker API allowlist enforce the network filtering. The upstream entrypoint uses iptables, ipset and dnsmasq inside the container. It is not an additional required feature. It must not replace the host boundaries.
- The image has extra packages built in, or the user installs them explicitly with apt, pip and npm. Termiplus does not use the upstream bootstrap variables that come from the environment. The socket proxy admits no new container environment fields.
- The official v0.16.0 image uses `--no-sandbox` as the default for Chromium. Termiplus keeps the sandbox of Chromium enabled. Termiplus validates Browser under Sysbox. There is no reason to adopt the upstream default here.
- The Open Terminal API version is the same. Missing convenience packages do not by themselves mean missing endpoints. The endpoints are Files, Git, events, skills, notebook, desktop and browser. The gateway forwards the native protocols. Real protocol tests and a package inventory answer different questions.

## Validation

The Sysbox smoke test checks these items:

- the native Desktop and the authenticated streams
- the selected wallpaper
- the Dolphin associations
- Python imports
- the execution of a pandas notebook
- a DOCX-to-PDF conversion
- a nested Docker build and run without network
- Compose and Buildx
- the recovery of the browser lock
- automation of the sandboxed Chromium

It also checks authentication failures. It also checks that a policy that explicitly disables Desktop denies Desktop.

`OPEN_TERMINAL_INFO` is an upstream setting. It adds Desktop action examples to the native `/system` prompt. Click and move use `x/y`. Only the destinations of drag use `to_x/to_y`.

The gateway also adds these requirements to the native OpenAPI field descriptions. It adds the raw pixel scale of the policy's `desktop_size` too. The gateway does not change the API or the validation.

A narrow xdotool wrapper replaces the unbounded pointer synchronization with a bounded check of the actual pointer position. Without this change, repeated clicks at the current position hang under TigerVNC and return HTTP 502.

Unknown X11 key warnings become failed actions with partial-batch progress. The smoke test covers these failures, the valid input after them, repeated native clicks and screenshot dimensions.

The operator of Open WebUI must enable the vision capability of a vision-capable model in the model settings of Open WebUI. Then screenshots reach the model as images.

## Local model verification (2026-11-05)

The tests used saved Open WebUI chats and its real streaming native-tool loop. They used Gemma 4 12B, including image results. Each run had a time budget and a tool-call budget. The tests used no replacement model and no custom desktop protocol.

A temporary local page supplied codes, button events and navigation that the test could observe independently. The model prompt was corrected to describe Chromium and the native type and key actions.

The last five runs after that correction were:

| Task | Reasoning (model setting) | Result |
| --- | --- | --- |
| Open visible desktop Chromium and read the page code | Off | Passed |
| Follow a link through a prepared native Browser tab | On | Passed |
| Open desktop Chromium and click a page button by screenshot | On | Failed: incorrect pixel targeting, no completed answer |
| Repeat visible desktop navigation and page-code reading | On | Passed |
| Click a button and follow a link in the native Browser tab | Off | Passed: both changed codes and server events verified |

Earlier runs showed three problems: the stall on repeated pointer input, normalized coordinates, and a confusion between key and text. The Browser fixture also needed an opened chat tab.

Test windows accumulated and reached the existing 512-process/thread limit. Then Chrome startup stalled. The test closed those windows and restarted the test browser. This restored the browser. The test kept the resource limits and the browser sandbox settings.

A manually controlled pixel click independently produced the expected button event. The click used the real Open WebUI Desktop API. After the verification, the test removed the test tabs and the temporary page server.

These results show a working native transport and successful browser interaction. They do not establish reliable screenshot-based mouse targeting for this local model. They do not guarantee that every tool-calling model succeeds.
