FROM golang:1.23-alpine AS build
WORKDIR /src
COPY go.mod go.sum* ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags='-s -w' -o /out/worker ./worker/cmd/worker
FROM alpine:3.21
# poppler-data (CJK CMaps) and font-noto-cjk are not optional extras: without a
# real Japanese font, pdftoppm fails to rasterise a CJK PDF and OCR never starts.
RUN apk add --no-cache \
      tesseract-ocr tesseract-ocr-data-eng tesseract-ocr-data-fra tesseract-ocr-data-jpn \
      poppler-utils poppler-data font-noto-cjk fontconfig ca-certificates \
 && fc-cache -f
COPY --from=build /out/worker /worker
ENTRYPOINT ["/worker"]
