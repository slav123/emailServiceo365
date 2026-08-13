FROM golang:1.25-alpine AS golang

# BUILD identifies the source revision; the Makefile passes the short git SHA.
# main.go's startup banner prints it alongside main.Version, so both ldflags
# must stay set or the banner reports an empty field.
ARG BUILD=unknown

WORKDIR /app
COPY . .

RUN go mod download
RUN go mod verify

RUN CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -ldflags="-s -w -X main.Version=`date -u +%Y%m%d.%H%M` -X main.Build=${BUILD}" -o /server .

FROM gcr.io/distroless/static-debian11

COPY --from=golang /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/
COPY --from=golang /server .

# Without this Gin runs in debug mode: route-registration spam at startup and
# ANSI colour codes in every CloudWatch log line.
ENV GIN_MODE=release

EXPOSE 8090

CMD ["/server"]
