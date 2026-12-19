# Bases fixadas por digest do índice multi-arquitetura (conferido nos registries em 2026-12-06). D-40.
# O go.mod exige go 1.26.10 (imposto pelo módulo do Argo v4.1.6); por isso a base de build é golang 1.26.10.
FROM golang:1.26.10-bookworm@sha256:5de7c99eb78ca5e515a4c340235d0955ec5964a5071c492c15503d7c267da473 AS build
WORKDIR /src
# go.mod antes do código: a camada de dependências só refaz quando elas mudam.
COPY go.mod go.sum ./
RUN go mod download
COPY . .
# Estático e sem caminhos da máquina de build: roda na imagem sem libc.
RUN CGO_ENABLED=0 go build -trimpath -o /out/intake-adapter ./cmd/intake-adapter \
    && CGO_ENABLED=0 go build -trimpath -o /out/burst ./cmd/burst

# static nonroot: sem shell nem gerenciador de pacotes, usuário 65532 (não root).
FROM gcr.io/distroless/static-debian12:nonroot@sha256:afa5c872c891853ca7fcf1f12c3edb23f7eeef36189728842dd51042ff57f7ab
COPY --from=build /out/intake-adapter /usr/local/bin/intake-adapter
# O burst vai na mesma imagem para rodar dentro do cluster (command: ["/usr/local/bin/burst", ...]).
COPY --from=build /out/burst /usr/local/bin/burst
USER 65532:65532
EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/intake-adapter"]
