FROM golang:1.22-alpine AS build
WORKDIR /src
COPY shared ./shared
COPY user-service ./user-service
WORKDIR /src/user-service
RUN go mod download
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/user-service ./cmd/api

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/user-service /user-service
EXPOSE 8082
USER nonroot:nonroot
ENTRYPOINT ["/user-service"]
