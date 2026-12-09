# syntax=docker/dockerfile:1
FROM golang:1.27.4-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download && go mod verify
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /wabot ./cmd/wabot

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /wabot /wabot
USER nonroot:nonroot
ENV WABOT_DATA_DIR=/data
VOLUME ["/data"]
ENTRYPOINT ["/wabot"]
# docker run --read-only --cap-drop=ALL --security-opt=no-new-privileges \
#   -v wabot-data:/data --env-file .env wabot
