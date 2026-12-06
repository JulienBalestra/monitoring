FROM golang:1.27

RUN go install golang.org/x/tools/cmd/goimports@latest && \
    go install golang.org/x/lint/golint@latest && \
    go install github.com/gordonklaus/ineffassign@latest
