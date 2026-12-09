# Workspace packages

This page is for server admins. It explains how to choose the Python packages and versions of the desktop image.

Workspace users cannot change this set for the whole server. They get what the image ships. Users can still install packages in their own home, as before.

## What the image ships

The desktop image has a Python environment in `/opt/workspace`. Jupyter, the notebook kernel and the user's `python3` use it.

The default list is in `image/desktop/requirements-workspace.in`. It has about 30 packages, such as numpy, pandas, scipy and matplotlib. The exact versions and hashes are in `image/desktop/requirements-workspace.lock`. A lock file names every package, with its version and hashes, including all dependencies.

## Change the packages (recommended)

Edit one local file, run one command, rebuild.

1. Copy the example file:

   ```sh
   cp deploy/workspace-packages.in.example deploy/workspace-packages.in
   ```

2. Edit `deploy/workspace-packages.in`. Use plain pip requirement syntax. One package per line:

   ```text
   numpy==1.26.4
   polars==1.9.0
   ```

3. Create the lock file:

   ```sh
   make lock-python
   ```

4. Build the images:

   ```sh
   make build
   ```

Rules for this method:

- Git ignores both `deploy/workspace-packages.in` and `deploy/workspace-packages.lock`. Your pins stay on your server. A `git pull` does not change them.
- Your lines add to the shipped packages. The shipped packages stay.
- A pin in your file wins over the shipped version. If a pin conflicts with another package, `make lock-python` stops and prints the pip error. Change the pin and run it again.
- `make lock-python` needs Docker. It runs in the same Debian image and the same Python as the desktop image. It resolves on amd64. The lock holds hashes for all wheels of each version, but termiplus tests the build on amd64 only.
- The build uses `deploy/workspace-packages.lock` when that file exists. Without it, the build uses the shipped lock. You pass no extra option.
- If `deploy/workspace-packages.in` is newer than the lock, the build stops with "run make lock-python". Run the command and build again.
- `make build` builds the desktop image on top of the terminal image it builds first. To build only the desktop image, run `image/build-desktop.sh <tag> <terminal image>`.
- Set `TERMINAL_IMAGE` in `deploy/.env` to the new desktop image.

## Update the versions later

1. Pull the new termiplus release.
2. Run `make lock-python`. It resolves the new shipped list together with your file.
3. Run `make build`.

A pin like `numpy==1.26.4` stays at that version until you change it. A line without a version, such as `polars`, takes the newest version when you run `make lock-python`.

## Use the released image (derived image)

You may run the released desktop image and not build it. Then write a small Dockerfile that starts from the released image and installs your lock:

```dockerfile
ARG VERSION
FROM ghcr.io/leon2003m/termiplus-desktop:${VERSION}
USER 0
COPY workspace.lock /tmp/workspace.lock
RUN /opt/workspace/bin/pip install --require-hashes --no-deps -r /tmp/workspace.lock \
    && chown -R 1000:1000 /opt/workspace
USER 1000:1000
```

The tested file is [`docs/examples/workspace-derived.Dockerfile`](examples/workspace-derived.Dockerfile). Use it as it is:

1. Create your lock file with `make lock-python`. Use a checkout of the same release as the image.
2. Copy `deploy/workspace-packages.lock` to `workspace.lock` next to the Dockerfile.
3. Run `docker build --build-arg VERSION=<version> -t <your image>:<version> .`
4. Set `TERMINAL_IMAGE` to your image.

The example installs with `--require-hashes` into `/opt/workspace`. It then runs `chown -R 1000:1000 /opt/workspace`. The workspace user has uid 1000, so keep this line.

## Advanced: another lock file at build time

`image/desktop/Dockerfile` reads the lock from a build stage named `workspace-lock`. You can replace the stage with a Docker build context. Put your lock in a directory, named `requirements-workspace.lock`:

```sh
docker build --build-arg BASE=<terminal image> \
  --build-context workspace-lock=<directory> image/desktop
```

`image/build-desktop.sh` does this for you.

## Why hashes are required

A package name and version are not enough. An attacker who takes over a package or its index can serve other files under the same version. A hash names the exact file. With `--require-hashes`, pip refuses every file that does not match, and every package without a hash.

The build stops with a clear message when the lock has no hashes. Always create the lock with `make lock-python`. Do not write it by hand.

## What is not supported

- Packages for single users. Users install those in their own home.
- The Open Terminal server environment `/opt/open-terminal`. Its packages are tied to `OPEN_TERMINAL_VERSION` in `image/Dockerfile` and to the Open WebUI integration. Do not change them.
- Packages from the system package manager (apt). Add those in your own derived image.
- A lock file without hashes.

## For maintainers

Run `make lock-python-shipped` to regenerate the shipped lock files. Run it after you change `OPEN_TERMINAL_VERSION` or `image/desktop/requirements-workspace.in`. `make lint` checks that the Open Terminal lock matches `OPEN_TERMINAL_VERSION`. `make test-image` checks the scripts without Docker.

The lock generator is pinned too. `image/pip-tools.lock` holds `pip-tools` and its dependencies with hashes. `image/lock-python.sh` installs them with `--require-hashes`. To update the generator, run `make lock-python-tools` (needs Docker). It installs `pip-tools` from PyPI once, without hashes, and writes a new `image/pip-tools.lock`. Review the diff of that file. Then run `make lock-python-shipped` and check that the shipped locks still change only as you expect.
