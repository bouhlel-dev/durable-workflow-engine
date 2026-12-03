FROM golang:1.23-alpine AS build
WORKDIR /src
COPY go.mod go.sum* ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags='-s -w' -o /out/api ./api/cmd/api

FROM alpine:3.21
RUN apk add --no-cache ca-certificates
COPY --from=build /out/api /api
EXPOSE 8080
ENTRYPOINT ["/api"]
