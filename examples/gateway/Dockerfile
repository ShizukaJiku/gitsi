FROM golang:1.27 AS build
WORKDIR /src
COPY go.mod ./
COPY cmd/ ./cmd/
COPY internal/ ./internal/
ARG GITSI_VERSION=
ARG GITSI_COMMIT=
ARG GITSI_BUILD_DATE=
RUN set -eu; \
    set --; \
    if [ -n "$GITSI_VERSION" ]; then \
      pkg=github.com/ShizukaJiku/gitsi/internal/version; \
      set -- -ldflags "-X $pkg.Version=$GITSI_VERSION -X $pkg.Commit=$GITSI_COMMIT -X $pkg.Date=$GITSI_BUILD_DATE"; \
    fi; \
    CGO_ENABLED=0 go build -trimpath "$@" -o /out/gitsi ./cmd/gitsi

FROM alpine:3.22
COPY --from=build /out/gitsi /usr/local/bin/gitsi
RUN apk add --no-cache openssh-keygen && mkdir -p /root/.gitsi && printf '%s\n' '{"version":1,"role":"hub"}' > /root/.gitsi/config.json
STOPSIGNAL SIGINT
ENTRYPOINT ["gitsi"]
CMD ["gateway", "up", "-listen", "0.0.0.0:9182"]
