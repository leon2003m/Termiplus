# Deterministic native tool validation

This document describes the tests that check the native model tools of Termiplus. The tests ran live on 2026-11-05. They used Open WebUI 0.13.0, Open Terminal 0.16.0, the deployed gateway and the desktop image. The desktop image has two changes. First, a wrapper around the xdotool tool no longer waits without limit for the mouse pointer to arrive at its position. Second, the image reports an unknown X11 key as a failure.

## Terms

| Term | Meaning |
| --- | --- |
| Open WebUI | The web interface that users and models use. It is an upstream project |
| Open Terminal | The upstream terminal server. It provides the native tools |
| native tool | A model tool that Open Terminal provides |
| gateway | The Termiplus service between Open WebUI and the workspace containers |
| workspace | The environment of one user. It runs in a container |
| Desktop | The shared XFCE desktop of a workspace |
| Browser | The native Browser tab of a chat. It runs in Chrome mode |
| Chrome mode | The mode of a Browser session in which Open Terminal controls a real Chromium browser. Open Terminal 0.19 has only this mode |
| adapter | A small piece of Open WebUI code that changes the arguments of a tool call before it sends the call. The `display_file` adapter is an example |
| DOM | The Document Object Model. It is the structure of a web page in the browser |
| PID limit | The maximum number of processes and threads in one workspace container. The workspace policy in deploy/policies.json sets it |
| xdotool | A Linux program that sends mouse and keyboard input to the X11 window system. The desktop image uses it for Desktop actions |
| unknown-key warning | The warning that xdotool prints for a key name that it does not know. It still exits with success |
| user-shell tool | The native tool `manage_terminal`. It reads or writes a terminal that the user can see in the Open WebUI interface |
| UI session | A connection of the Open WebUI interface to a workspace: a terminal tab or a Browser tab. These tools need it |
| TOKEN_FILE | A shell variable that you set in your own shell before the docker exec command. It holds the name of a file that contains the bearer token |
| call total | The number of tool calls in the JSON report |
| callable | A function that Open WebUI creates for a model from the OpenAPI specification of a tool |
| OpenAPI specification | The machine-readable description of the tools of a connection |
| PTY | A pseudo-terminal. It gives a shell a terminal connection |
| fixture | A small local web page and server. They record input events for the tests |
| scratch connection | A disposable connection with the policy prefix `/p/scratch`. It uses a separate scratch workspace |
| scratch workspace | A workspace that exists only for the test. The gateway removes it later |
| exit status | The number that a command returns when it ends. Zero means success. Any other number means failure |
| ref | A reference to an element in an accessibility snapshot of a Browser tab |
| batch | A list of actions that one tool call runs in order |
| preflight | The check of a whole batch before the first action runs |
| kiosk mode | A Chromium mode that shows one page in full screen |
| X11 key | A key name that the X11 window system knows |
| schema fingerprint | A SHA-256 hash of the tool schemas. The report contains it |
| partial-batch progress | The report of the actions that finished before a batch stopped with an error |

## Result summary

The script covers these items:

- All **18 native model tools** that Open WebUI 0.14.3 makes from Open Terminal 0.19.4.
- All their published top-level parameters.
- All **7 Desktop / 11 Browser actions**.

Each item has a positive test.

The script has not run live with these versions. The results below are from 2026-11-05. They apply to the 23 tools of Open Terminal 0.16.0.

Two consecutive full runs passed **39 cases** each. An external review followed. After the review, the final run passes **40 cases**. The final run adds a check of the live published Desktop coordinate guidance. All three runs include 51 intentionally rejected calls.

## How the tests work

The inventory comes from the function `get_terminal_tools` of Open WebUI. Since Open WebUI 0.13.5, the function is `get_machine_tools`. The contract script now uses the new name. The function runs after the OpenAPI conversion and after the `display_file` adapter. The tests call the returned callables directly with fixed inputs. No model inference takes place.

The requests use the same configured gateway connection as chat tool execution. They also use the same authenticated user and chat headers.

An HTTP success is not sufficient. The assertions check these items:

- file bytes
- process output and status
- decoded PNGs
- accessibility snapshots
- GUI events

## Extracted tools and checks

| Native tool | Deterministic checks |
| --- | --- |
| `get_info` | Nonempty operator environment information |
| `write_file` | Parent creation, exact UTF-8 byte count, overwrite |
| `read_file` | Exact UTF-8 contents, inclusive line range, image decoding; missing file, invalid range and unsupported binary |
| `list_files` | Expected file/directory entries; missing directory |
| `replace_file_content` | Sequential and line-scoped replacements; ambiguous match leaves the file unchanged; missing file |
| `grep_search` | Literal/regex, case folding, include filter, file-only results and result limit; malformed regex and missing path |
| `match_files` | Ranked content match, hidden-file option and pagination parameters; blank query and missing directory |
| `search_files` | Filename, hidden/default behavior, file/directory filters, newest-first order and limit; invalid type and order |
| `glob_search` | Glob, exclusion, type and limit; missing directory |
| `display_file` | Existing/missing viewer metadata, including the `page`/`inline` arguments of the Open WebUI adapter |
| `run_command` | CWD/environment, stdout/stderr, async start, wait/tail, background start and nonzero exit; invalid wait |
| `list_processes` | Started process appears in this chat's list |
| `get_process_status` | Completion, output, cursor and tail; missing process |
| `send_process_input` | Real stdin round trip; exited and missing process |
| `kill_process` | SIGTERM and SIGKILL followed by observed killed status; missing process |
| `manage_terminal` | Create, view, update and delete; output of a shell with an attached UI PTY; the shell stays after a UI disconnect; missing shell and missing parameters |
| `manage_desktop` | Screenshot as a decodable nonuniform PNG at the policy's `desktop_size` (`--desktop-size`; the script default 1920×1080 is what the shipped policies use, without the policy field the size is 1280×800). Every action; left/middle/right click, all scroll directions, Unicode paste, keys, repeated unchanged-position clicks and batches; invalid method and fields, bounds, whole-batch preflight, unknown X11 keys and partial-batch progress |
| `manage_browser` | Empty initial state, create, view, screenshot, delete, selected tab and two-tab state. Every action, navigation history/reload, coordinates, refs and ref-based replacement, explicit tab, Unicode, buttons, scroll directions and repeated clicks; invalid URLs/keys/refs/bounds/fields, unknown session, preflight and partial-batch progress |

For `run_command` in a saved chat, Open WebUI watches a command that still runs. The script replaces this watcher with a test-only fixture. The real watcher starts a model reply.

The tests also check the descriptions of operations and nested coordinate fields. They check the actual Open WebUI tool specifications. This check must fail in two cases:

- Someone removes the gateway annotation.
- An upstream schema change loses the guidance.

Desktop actions: `click`, `double_click`, `move`, `drag`, `scroll`, `type`, `key`.
Browser actions add `navigate`, `back`, `forward`, `reload`.

## Local test page

A local HTTP fixture records DOM input (the input that reaches the web page), mouse events and scroll events. The recording is independent of the action response.

- The shared Desktop opens the fixture page in a dedicated sandboxed Chromium profile in kiosk mode.
- Browser opens the fixture page in native Chrome mode.
- The test closes one browser before the next browser starts. This keeps the number of processes under the PID limit.

The assertions observe these results:

- Scroll assertions observe actual changes of the scroll position.
- Drag assertions observe the mouse release at the requested destination.
- Two cases verify `completed_actions=1`, `failed_action_index=1` and that the first action actually happened. The cases are an unknown Desktop key and a deliberately stale Browser ref after a successful click.

## Reproduce

The runner is `.github/scripts/native-tool-contract.py`. Its local page and server is `.github/scripts/native-tool-fixture.py`. Both scripts run inside the existing Open WebUI backend environment.

Use an existing authorized admin bearer token from a secret source. An Open WebUI 0.14 sign-in token lives 15 minutes. Get it immediately before the run. The script does not create a database user, a permanent key or an authentication setting. The script loads the existing secret file of the backend only when it must import the normal Open WebUI configuration. The script does not mint tokens.

Copy the two scripts into the backend container. For example:

```sh
docker cp .github/scripts/native-tool-contract.py open-webui:/tmp/native-tool-contract.py
docker cp .github/scripts/native-tool-fixture.py open-webui:/tmp/native-tool-fixture.py
```

Give the bearer token on stdin. Before you run the command, set the shell variable `TOKEN_FILE` in your own shell to the name of an existing protected file that contains the token. The command reads this file with the shell redirection operator <. Select the disposable scratch connection:

```sh
docker exec -i -e PYTHONPATH=/app/backend open-webui \
  python /tmp/native-tool-contract.py \
  --terminal-id termiplus-scratch --token-stdin \
  --output /tmp/native-tool-contract-report.json < "$TOKEN_FILE"
docker cp open-webui:/tmp/native-tool-contract-report.json /tmp/native-tool-contract-report.json
```

Alternatively, give `OWUI_TEST_TOKEN` inside the backend process. Do not put the token in command-line arguments. This test run did not create or keep an admin-key file.

The runner refuses connection URLs outside `/p/scratch`. The runner creates a new saved test chat. This chat gives a separate scratch workspace. It does not use an existing personal desktop.

Each run owns these items:

- a random directory `/tmp/tp-native-contract-*`
- the processes of the run
- the browser tabs and the browser profile of the run
- the PTY of the run

Cleanup runs even after an assertion fails. Cleanup closes these resources. The empty saved test chat stays as a trace. The gateway reclaims the disposable workspace through its normal idle lifecycle. Do not run more than one instance against the same scratch context.

The JSON output contains these items:

- the results of each case
- the durations
- a schema fingerprint
- the positive and negative counts of each tool
- the covered parameter names of each tool

The exit status is nonzero in these cases:

- An assertion fails.
- A tool, action or parameter has no coverage.
- The tool inventory changes.

Therefore a future upstream tool cannot silently fall out of coverage. The fixture polling and the cleanup also make real tool calls. Therefore the call totals in the report (the number of tool calls for each tool) are not a count of distinct behavioral assertions.

## Scope and observed upstream behavior

The tests verify these functions:

- callable generation
- HTTP serialization
- live gateway routing
- native execution

The tests do not prove these points:

- A particular model selects the right tool.
- A particular model infers pixel coordinates.
- A particular model completes arbitrary tasks.

Two areas are outside this callable suite:

- The rendering of the `display_file` viewer by Open WebUI.
- The persistence of model results and images.

The tests do check the viewer metadata and the image transport. Other existing gateway tests cover authentication and tenant isolation.

Browser tools and user-shell tools need a UI session of Open WebUI. Without it, they return HTTP 404. The first 404 responses in the suite are intentional. Then the test runner opens a Browser session and attaches a terminal (PTY), and the suite verifies success.

These 18 model tools do not include the endpoints of notebook, Git, upload and lifecycle UI. Existing native image smoke tests cover notebooks and other image capabilities separately.

Open WebUI converts the OpenAPI specification. After this conversion, optional numeric query parameters appear as strings. The tests use this actual published contract. Also, `grep_search.include` and `glob_search.exclude` accept one string pattern. They do not accept an array. The native adapter of Open WebUI removes `display_file.page` before the terminal request. Open WebUI itself shows the viewer.

The desktop image changes the unknown-key warnings of xdotool into a failed exit status. Therefore an unknown but syntactically valid X11 key name returns HTTP 502. The image does not return a misleading successful screenshot. The suite checks these three points:

- the failure
- partial-batch progress after a preceding click
- the recovery with a valid key

Browser rejects unknown key names with HTTP 400.

## External review and independent proof

OpenCode ran the first source review alone. It used the available DeepSeek V4.1 Flash model. Its [five findings and fixes](reviews/2026-11-05-deepseek-native-review.md) include saved-profile recovery and missing overrides for inherited shortcuts.

Then a fresh session wrote and ran its own test harness. It used the source, the upstream protocol references and a disposable scratch chat of a normal user. It did not receive this suite, the results of this suite or the first review. Its final [independent report and scripts](../test/native-independent/INDEPENDENT_PROOF.md) record **42 passed, 1 partial, 0 failed**.

- The harness called all 23 native HTTP operations. This includes positive user-shell input and output through an attached PTY.
- Browser actions showed DOM effects.
- Desktop key and type created a file. The harness read the file back independently.
- The partial case is the rendering of the file viewer.

The independent harness did not independently establish two points: the Desktop pointer effects and the Open WebUI callable generation. This callable suite covers these separate obligations.

The later [frontend acceptance](reviews/2026-11-05-frontend-acceptance.md) separately verifies these items through the real Open WebUI UI:

- the rendered text, image and PDF views
- the delivery from the model to the viewer, and the download
- the shared Desktop
- the Chrome browser

The frontend acceptance does not change the scope or the partial result of the independent harness.
