# Browser end-to-end test through Open WebUI

Test-only and VM-only. It applies `deploy/firewall.sh`, creates and removes
Docker networks and volumes, and refuses to start next to a live deployment.
Run it only on a disposable VM, never on a host that serves users. It is not
part of CI and not part of `make check` (only its shell scripts are linted).

`remote.sh` copies the checkout to a VM and runs `run.sh` there; see the header
of `run.sh` for the sub-commands and `e2e.py` for the check names. It copies only
files that git tracks, with your uncommitted edits. It never copies secrets,
`.env` files, MCP data, backups or netpolicy state. To include a new file, run
`git add -N FILE` first. The copy on the VM is removed at the end.

`run.sh down` removes only what `run.sh up` created. It removes nothing if the
state of `up` is missing, or if the Docker daemon or the network is not the one
of that run. It names other termiplus resources and ends with an error. Remove
those by hand.

`14_console_actions` covers the console's per-session Reset, the Wipe home
button (hidden by default, shown with `ALLOW_HOME_REMOVE=1`, never confirmed
there) and the chat panel's "Open
console" fallback after a failed Restart. It runs alone with
`run.sh test 14_console_actions` after `run.sh up`.

`08b_backup_restore` tests backup and restore through the user interface. As
alice on the persistent workspace, it writes a file ("version 1"), takes a
backup with the chat panel's "Back up now" button, then changes the file and
adds a new file. In the console it clicks Restore on the backup and accepts the
dialog. The file says "version 1" again, the new file stays and the workspace
starts again. Then it checks the Download link and deletes the backup with the
console's Delete button. Screenshots start with `08b_`.

The stub model (`stub_model.py`) is a fixture. The tests send each script in a
fenced code block, so Open WebUI shows the prompt as code and does not read
`$...$` as math. The stub answer starts with `STUB-DONE Test stub: tool result`
and shows the result as a code block (command output) or as indented JSON.
