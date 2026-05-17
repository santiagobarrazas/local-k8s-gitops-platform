FROM golang:1.22-alpine AS build
WORKDIR /src
COPY shared ./shared
COPY ticket-service ./ticket-service
WORKDIR /src/ticket-service
RUN go mod download
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/ticket-service ./cmd/api

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/ticket-service /ticket-service
EXPOSE 8083
USER nonroot:nonroot
ENTRYPOINT ["/ticket-service"]
