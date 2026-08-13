FROM golang:1.25-alpine AS golang

WORKDIR /app
COPY . .

RUN go mod download
RUN go mod verify

RUN CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -ldflags="-s -w -X main.Version=`date -u +%Y%m%d.%H%M`" -o /server .

FROM gcr.io/distroless/static-debian11

COPY --from=golang /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/
COPY --from=golang /server .

EXPOSE 8090

CMD ["/server"]
