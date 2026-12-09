# Per-user terminal image. Plain Debian plus the Open Terminal server.
# Runs under gVisor (runsc) or Sysbox, so sudo inside is root only inside
# the sandbox, not on the host.
# The base is pinned to a tag and digest; Updatecli refreshes the digest
# (updatecli.d/docker-images.yaml).
ARG BASE=debian:trixie-slim@sha256:8aa5a7bf5a1955bddbe7d74fcdd0b91ab30e74362a8b73af672b0481b35b44a0
FROM ${BASE}

ARG OPEN_TERMINAL_VERSION=0.18.9
ARG VERSION=dev
ARG REVISION=unknown
ARG DEBIAN_FRONTEND=noninteractive

LABEL org.opencontainers.image.title="termiplus-terminal" \
      org.opencontainers.image.description="Per-user Open Terminal sandbox for termiplus (run under gVisor or Sysbox)" \
      org.opencontainers.image.source="https://github.com/leon2003m/termiplus" \
      org.opencontainers.image.licenses="GPL-3.0-only" \
      org.opencontainers.image.version="${VERSION}" \
      org.opencontainers.image.revision="${REVISION}"

SHELL ["/bin/bash", "-o", "pipefail", "-c"]

RUN apt-get update && apt-get install -y --no-install-recommends \
        sudo ca-certificates curl wget git openssh-client jq less vim-tiny nano \
        procps iproute2 iputils-ping dnsutils unzip zip xz-utils tree file \
        build-essential pkg-config \
        python3 python3-venv python3-pip python3-dev \
        nodejs npm \
        sqlite3 ripgrep fd-find rsync bc pipx \
    && rm -rf /var/lib/apt/lists/*

# Office work for models (docs/agents.md): documents, spreadsheets, OCR and
# search, so the common tasks need neither root nor apt.
RUN apt-get update && apt-get install -y --no-install-recommends \
        pandoc poppler-utils libreoffice-writer-nogui libreoffice-calc-nogui libreoffice-impress-nogui \
        python3-openpyxl python3-docx python3-pil \
        tesseract-ocr tesseract-ocr-eng tesseract-ocr-deu \
        recollcmd locales-all \
    && rm -rf /var/lib/apt/lists/*

# Open Terminal (MIT) in its own venv, outside the user's PATH so the model's
# pip installs never touch the server.
# The lock file pins every package with hashes (make lock-python-shipped regenerates it
# from OPEN_TERMINAL_VERSION). pip refuses anything without a matching hash.
COPY requirements-open-terminal.lock /tmp/requirements-open-terminal.lock
RUN grep -q "^open-terminal==${OPEN_TERMINAL_VERSION} " /tmp/requirements-open-terminal.lock \
    && python3 -m venv /opt/open-terminal \
    && /opt/open-terminal/bin/pip install --no-cache-dir --require-hashes --no-deps \
        -r /tmp/requirements-open-terminal.lock \
    && rm /tmp/requirements-open-terminal.lock

# Literal $HOME/$PATH are meant for .bashrc, not for expansion at build time.
# hadolint ignore=SC2016
RUN useradd -m -u 1000 -s /bin/bash user \
    && echo 'user ALL=(ALL) NOPASSWD:ALL' > /etc/sudoers.d/user \
    && chmod 0440 /etc/sudoers.d/user \
    && printf '%s\n' \
        'export PATH="$HOME/.local/bin:$PATH"' \
        'export NPM_CONFIG_PREFIX="$HOME/.local"' \
        '# Use a venv for Python packages: python3 -m venv ~/.venv && . ~/.venv/bin/activate' \
        >> /home/user/.bashrc \
    && chown -R user:user /home/user

# Interactive terminals: Open Terminal starts $SHELL and falls back to
# /bin/sh. bash-ctty starts bash with the PTY as controlling terminal, so job
# control works. Commands run by the model use /bin/sh -c and are unaffected.
COPY bash-ctty /usr/local/libexec/termiplus/bash
COPY start /usr/local/libexec/termiplus/start
COPY start-docker /usr/local/bin/start-docker
COPY apt-docker.conf /etc/apt/apt.conf.d/90termiplus-docker
RUN chmod 0755 /usr/local/libexec/termiplus/bash /usr/local/libexec/termiplus/start /usr/local/bin/start-docker

# Agent setup: the workspace manifest (~/AGENTS.md, which Open WebUI reads into
# every chat), skills for Open Terminal's /skills and tp-status.
COPY agent/agent-setup /usr/local/libexec/termiplus/agent-setup
COPY agent/bin/ /usr/local/bin/
COPY agent/skills/ /usr/share/termiplus/skills/
RUN chmod 0755 /usr/local/libexec/termiplus/agent-setup /usr/local/bin/tp-status \
    && mkdir -p /etc/termiplus \
    && chmod -R a+rX /usr/share/termiplus

USER 1000:1000
WORKDIR /home/user
# USER names the account in the tool description Open Terminal gives the
# model. Commands wait up to 60 s so their output comes back with run_command:
# without it every call returns "running" and models have to poll, which small
# ones do badly. Coding agents are off: Open WebUI probes /agents on every model
# list, which would start agent CLIs as the user. Override OPEN_TERMINAL_ENABLE_AGENTS
# (or set the OPEN_TERMINAL_AGENTS allow-list) in the container environment. Open
# Terminal 0.18 has no session limit by default, so the old cap of 16 is kept.
ENV HOME=/home/user \
    USER=user \
    SHELL=/usr/local/libexec/termiplus/bash \
    OPEN_TERMINAL_EXECUTE_TIMEOUT=60 \
    OPEN_TERMINAL_ENABLE_DESKTOP=false \
    OPEN_TERMINAL_ENABLE_BROWSER=false \
    OPEN_TERMINAL_ENABLE_AGENTS=false \
    OPEN_TERMINAL_MAX_SESSIONS=16 \
    OPEN_TERMINAL_EXECUTE_DESCRIPTION="Debian container of your own; nothing here affects the host. sudo works without a password (e.g. sudo apt-get update && sudo apt-get install -y PACKAGE). Waits up to 60 s and returns the output; if status is still running, use get_process_status."
EXPOSE 8000

HEALTHCHECK --interval=30s --timeout=5s --start-period=20s --retries=3 \
    CMD ["curl", "-fsS", "-o", "/dev/null", "http://127.0.0.1:8000/health"]

# The API key comes from OPEN_TERMINAL_API_KEY, set per container by the gateway.
# start points resolv.conf at the DNS forwarder when the gateway passes one.
ENTRYPOINT ["/usr/local/libexec/termiplus/start"]
CMD ["/opt/open-terminal/bin/open-terminal", "run", "--host", "0.0.0.0", "--port", "8000", "--cwd", "/home/user"]
