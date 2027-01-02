FROM --platform=$BUILDPLATFORM golang:1.27-alpine AS go-base
FROM go-base AS build
WORKDIR /src
COPY go.* ./
RUN go mod download
COPY . .
ARG TARGETOS TARGETARCH TARGETVARIANT
RUN --mount=type=cache,target=/root/.cache/go-build \
    if [ "$TARGETARCH" = "arm" ]; then export GOARM="${TARGETVARIANT#v}"; fi && \
    CGO_ENABLED=0 GOOS="$TARGETOS" GOARCH="$TARGETARCH" go build -trimpath -ldflags="-s -w" -o /out/aissh .

# Use the public CA bundle from the Go stage to bootstrap Debian's own
# signed packages over HTTPS, including on slim images without a CA bundle.
FROM debian:trixie-slim AS debian-base
RUN sed -i 's|http://deb.debian.org|https://deb.debian.org|g' /etc/apt/sources.list.d/debian.sources

FROM debian-base AS shell-build
RUN --mount=type=bind,from=go-base,source=/etc/ssl/certs/ca-certificates.crt,target=/tmp/ca.crt \
    export DEBIAN_FRONTEND=noninteractive && \
    apt-get -o Acquire::Retries=3 -o Acquire::https::CaInfo=/tmp/ca.crt update && \
    apt-get -o Acquire::Retries=3 -o Acquire::https::CaInfo=/tmp/ca.crt install -y --no-install-recommends \
        gcc libc6-dev linux-libc-dev libseccomp-dev
COPY deploy/workspace-shell.c /src/workspace-shell.c
RUN cc -Os -Wall -Wextra -Werror -fstack-protector-strong -Wl,-z,relro,-z,now \
    -o /workspace-shell /src/workspace-shell.c -lseccomp

FROM debian-base
LABEL io.aissh.runtime="1"
LABEL io.aissh.standalone="1"
# Debian bundles the SFTP tools with OpenSSH. Keep ssh and scp, which
# uses the remote host's file-transfer subsystem over ssh.
RUN --mount=type=bind,from=go-base,source=/etc/ssl/certs/ca-certificates.crt,target=/tmp/ca.crt \
    export DEBIAN_FRONTEND=noninteractive && \
    apt-get -o Acquire::Retries=3 -o Acquire::https::CaInfo=/tmp/ca.crt update && \
    apt-get -o Acquire::Retries=3 -o Acquire::https::CaInfo=/tmp/ca.crt install -y --no-install-recommends \
        ca-certificates tzdata openssl openssh-server openssh-client socat tini libseccomp2 \
        bash bash-completion coreutils procps psmisc less nano vim file tree rsync \
        zip unzip tar xz-utils bzip2 curl wget iputils-ping iproute2 net-tools \
        knot-dnsutils netcat-openbsd git python3 python3-venv python3-pip \
        jq ripgrep mawk sed && \
    rm -f /usr/bin/sftp /usr/lib/openssh/sftp-server /usr/lib/sftp-server \
        /usr/share/bash-completion/completions/sftp && \
    rm -rf /var/lib/apt/lists/* /var/cache/apt/archives/* /etc/ssh/ssh_host_* && \
    ln -s /usr/bin/kdig /usr/local/bin/dig
COPY --from=shell-build /workspace-shell /usr/local/libexec/workspace-shell
RUN useradd --uid 10001 --user-group --no-create-home --shell /usr/sbin/nologin aissh && \
    mkdir -m 0700 /data && chown aissh /data && \
    useradd --uid 1000 --user-group --create-home --shell /bin/bash --password '*' shell && \
    mkdir -p /run/sshd /keys /bridge /ssl /config && \
    for i in $(seq 0 12); do \
      useradd --uid "$((20000 + i))" --user-group --no-create-home -d "/run/aissh/home-ws$i" \
        --shell /usr/local/libexec/workspace-shell --password '*' "ws$i" || exit 1; \
    done && \
    printf '%s\n' 'if [[ $- == *i* && -z ${BASH_COMPLETION_VERSINFO:-} ]]; then . /usr/share/bash-completion/bash_completion; fi' >> /etc/bash.bashrc && \
    printf '%s\n' 'export PS1="\[\e[1;32m\]\u@\h\[\e[0m\]:\[\e[1;34m\]\w\[\e[0m\]\$ "' > /home/shell/.bashrc && \
    chown shell:shell /home/shell/.bashrc
COPY deploy/cloud-entry.sh /usr/local/bin/cloud-entry
COPY deploy/sshd_config /etc/ssh/sshd_config
COPY deploy/sshd_local /etc/ssh/sshd_local
COPY --chmod=0755 deploy/cloud-view /usr/local/libexec/cloud-tools/ps
RUN cd /usr/local/libexec/cloud-tools && for tool in top df ip ifconfig hostname lscpu; do ln -s ps "$tool" || exit 1; done
COPY --from=build /out/aissh /usr/local/bin/
ENV AISSH_DATA=/data AISSH_LISTEN=:8080
ENTRYPOINT ["/usr/local/bin/aissh"]
CMD ["standalone"]
