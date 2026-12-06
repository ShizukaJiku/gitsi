FROM golang:1.27 AS build
WORKDIR /src
COPY go.mod ./
COPY cmd/ ./cmd/
COPY internal/ ./internal/
RUN CGO_ENABLED=0 go build -trimpath -o /out/gitsi ./cmd/gitsi

FROM alpine:3.22
COPY --from=build /out/gitsi /usr/local/bin/gitsi
RUN mkdir -p /root/.gitsi && printf '%s\n' '{"version":1,"role":"hub"}' > /root/.gitsi/config.json
STOPSIGNAL SIGINT
ENTRYPOINT ["gitsi"]
CMD ["gateway", "up", "-listen", "0.0.0.0:9182"]
