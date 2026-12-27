FROM --platform=$BUILDPLATFORM golang:1.27-alpine AS build
WORKDIR /src
COPY go.* ./
RUN go mod download
COPY . .
ARG TARGETOS TARGETARCH TARGETVARIANT
RUN --mount=type=cache,target=/root/.cache/go-build \
    if [ "$TARGETARCH" = "arm" ]; then export GOARM="${TARGETVARIANT#v}"; fi && \
    CGO_ENABLED=0 GOOS="$TARGETOS" GOARCH="$TARGETARCH" go build -trimpath -ldflags="-s -w" -o /out/aissh .

FROM alpine:3.23 AS shell-build
RUN apk add --no-cache build-base linux-headers libseccomp-dev
COPY deploy/workspace-shell.c /src/workspace-shell.c
RUN cc -Os -Wall -Wextra -Werror -fstack-protector-strong -Wl,-z,relro,-z,now \
    -o /workspace-shell /src/workspace-shell.c -lseccomp

FROM alpine:3.23
LABEL io.aissh.runtime="1"
LABEL io.aissh.standalone="1"
RUN apk add --no-cache ca-certificates tzdata openssh-server openssh-keygen socat \
      bash coreutils curl git python3 less nano procps tini libseccomp && \
    adduser -D -H -u 10001 aissh && mkdir -m 0700 /data && chown aissh /data && \
    adduser -D -u 1000 -s /bin/bash shell && \
    mkdir -p /run/sshd /keys /bridge /ssl /config && \
    for i in $(seq 0 12); do \
      adduser -D -H -h / -s /usr/local/libexec/workspace-shell -u "$((20000 + i))" "ws$i" || exit 1; \
    done && \
    sed -i -E 's/^((shell|ws[0-9]+):)[^:]*/\1*/' /etc/shadow && \
    printf '%s\n' 'export PS1="\[\e[1;32m\]\u@\h\[\e[0m\]:\[\e[1;34m\]\w\[\e[0m\]\$ "' > /home/shell/.bashrc && \
    chown shell:shell /home/shell/.bashrc
COPY deploy/cloud-entry.sh /usr/local/bin/cloud-entry
COPY deploy/sshd_config /etc/ssh/sshd_config
COPY deploy/sshd_local /etc/ssh/sshd_local
COPY --from=shell-build /workspace-shell /usr/local/libexec/workspace-shell
COPY --from=build /out/aissh /usr/local/bin/
ENV AISSH_DATA=/data AISSH_LISTEN=:8080
ENTRYPOINT ["/usr/local/bin/aissh"]
CMD ["standalone"]
