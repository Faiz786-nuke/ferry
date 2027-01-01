# Sample services and load generator, used by the demo and the cluster test.
FROM golang:1.27-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY examples examples
RUN CGO_ENABLED=0 go build -trimpath -o /out/ ./examples/orders-go ./examples/load
# What ferry convert made of orders-node. It has its own go.mod.
RUN cd examples/orders-converted && CGO_ENABLED=0 go build -trimpath -o /out/orders-converted .

FROM node:24-alpine
WORKDIR /app
COPY examples/orders-node/package.json examples/orders-node/package-lock.json ./
RUN npm ci --omit=dev --no-audit --no-fund
COPY examples/orders-node/server.js ./
COPY --from=build /out/ /usr/local/bin/
USER node
CMD ["node", "server.js"]
