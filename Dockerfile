# Imagen de bugsnag-sync: un binario estático sobre distroless, sin shell.
#   docker build -t bugsnag-sync .
#   docker run --rm --env-file .env bugsnag-sync sync
FROM golang:1.23-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG VERSION=dev
RUN CGO_ENABLED=0 go build -trimpath \
    -ldflags "-s -w -X github.com/reSTART-Labs/bugsnag-sync/pkg/common.PackageVersion=${VERSION}" \
    -o /out/bugsnag-sync .

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/bugsnag-sync /bugsnag-sync
USER nonroot:nonroot
ENTRYPOINT ["/bugsnag-sync"]
CMD ["sync"]
