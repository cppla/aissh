FROM golang:1.27-alpine AS build
WORKDIR /src
COPY go.* ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/aissh .

FROM alpine:3.23
RUN apk add --no-cache ca-certificates tzdata && \
    adduser -D -H -u 10001 aissh && mkdir -m 0700 /data && chown aissh /data
COPY --from=build /out/aissh /usr/local/bin/
USER aissh
ENV AISSH_DATA=/data AISSH_LISTEN=:8080
EXPOSE 8080
ENTRYPOINT ["aissh"]
CMD ["serve"]
