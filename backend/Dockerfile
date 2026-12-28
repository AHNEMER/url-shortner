FROM golang:1.26-alpine AS build

WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG SERVICE=shortener
RUN CGO_ENABLED=0 GOOS=linux go build -o /fold ./cmd/${SERVICE}

FROM alpine:3.21

RUN apk add --no-cache ca-certificates wget
COPY --from=build /fold /usr/local/bin/fold

EXPOSE 8080 8081
CMD ["fold"]
