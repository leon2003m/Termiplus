# Derived desktop image with your own workspace packages.
# Use it when you run the released desktop image and do not build it yourself.
# See docs/workspace-packages.md.
#
# Build (workspace.lock is your lock file from make lock-python):
#   mkdir ctx && cp deploy/workspace-packages.lock ctx/workspace.lock
#   cp docs/examples/workspace-derived.Dockerfile ctx/Dockerfile
#   docker build --build-arg VERSION=<version> -t my-termiplus-desktop:<version> ctx
ARG VERSION
FROM ghcr.io/leon2003m/termiplus-desktop:${VERSION}

USER 0
COPY workspace.lock /tmp/workspace.lock
# --require-hashes makes pip refuse any file whose hash is not in the lock.
# The chown keeps the ownership of the base image: the workspace belongs to uid 1000.
RUN grep -q -- '--hash=sha256:' /tmp/workspace.lock \
    && /opt/workspace/bin/pip install --no-cache-dir --require-hashes --no-deps -r /tmp/workspace.lock \
    && rm /tmp/workspace.lock \
    && chown -R 1000:1000 /opt/workspace
USER 1000:1000
