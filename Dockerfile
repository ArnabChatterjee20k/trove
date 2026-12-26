FROM node:22.24.0-alpine AS web
WORKDIR /app/web
COPY web/package.json web/package-lock.json ./
RUN npm ci
COPY web ./
RUN npm run build

FROM golang:1.27.5-alpine AS server
WORKDIR /app
COPY go.mod go.sum ./
RUN go mod download
COPY cmd cmd
COPY internal internal
COPY web/web.go web/web.go
COPY --from=web /app/web/dist web/dist
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /memorylane ./cmd/memorylane

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=server /memorylane /memorylane
EXPOSE 8080
ENTRYPOINT ["/memorylane"]
