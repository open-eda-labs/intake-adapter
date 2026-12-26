# intake-adapter

Fronteira de confiança na frente do Argo Workflows: autenticação da origem, normalização para CloudEvents, dedup pelo nome determinístico do Workflow (sem janela), limites de tempestade e kill switch. Um adapter por fonte (Grafana, Azure Monitor, Datadog se houver).

## Estado

Implementado e testado em processo (`go test -race ./...`), mas ainda não executado contra um cluster: o roteiro do dia 3 está em [docs/g-p3-roteiro.md](docs/g-p3-roteiro.md). Etapas do plano: P3. Decisões relacionadas: D-04, D-10, D-21, D-22, D-36. Desenho: [spec](docs/superpowers/specs/2026-12-06-intake-adapter-design.md). Plano de implementação: [plano](docs/superpowers/plans/2026-12-06-intake-adapter.md).

## Como funciona

1. O Grafana faz `POST /v1/grafana` (e `GET /healthz` responde 200).
2. Com o kill switch ligado, o adapter responde 200 e descarta. Senão, lê o corpo (limite `INTAKE_MAX_BODY`) e confere o HMAC.
3. Normaliza cada alerta do lote para um CloudEvent do contrato `triage-contract`; o id do evento define o nome do Workflow.
4. Grava no MinIO (payload store) o corpo bruto (`grafana/<dia>/<sha256>.json`) e, por alerta, o evento normalizado (`events/<sha256 do id>.json`), e só então despacha: o Workflow nunca aponta para um dataref ou event-ref inexistente. Falha em qualquer gravação responde 502 com `error:store` e não despacha.
5. Chama `SubmitWorkflow` na API gRPC do Argo Server com o nome `triage-<hash>` (40 hex do SHA-256 de fonte e id) e os parâmetros `event-id`, `dataref` (corpo bruto), `event-ref` (`s3://bucket/events/<hash>.json`, o evento normalizado) e `traceparent`. Nome repetido (`AlreadyExists`) vira `duplicate`: a dedup é do próprio Argo.
6. Cada decisão vai para o arquivo de auditoria; limites de tempestade (semáforo de `INTAKE_MAX_INFLIGHT`, teto diário) respondem 429 ou descartam.

### Poller do GitHub (CI fixer, ADR-0023)

Com `INTAKE_GITHUB_REPOS`, o adapter também consulta o GitHub a cada 5 minutos, sem porta pública:

1. `GET /repos/{repo}/actions/runs?status=failure&created=>=<agora menos 1 h>`, com token só de leitura. Com o kill switch ligado, não consulta.
2. Ficam fora, sem virar evento: execução que não falhou, de fork (`head_repository` diferente do repositório) e de branch `ci-fix/*` ou `vuln-fix/*`. Execução que o contrato recusa fica fora e é contada no log.
3. Cada execução vira um `ci.failed`, com id `<owner/repo>:<run_id>:<run_attempt>` e `dataref` na URL da execução na API. Título, mensagem e autor do commit não entram no evento, e o corpo da API não é guardado.
4. Daí em diante é o caminho do webhook (`server.Ingest`): `received` na auditoria, evento no MinIO, semáforo, teto diário e `SubmitWorkflow` no `INTAKE_CI_TEMPLATE`, com nome `ci-fix-<hash>`.
5. O poller lembra por 1 h o que foi `accepted` ou `duplicate` e não manda de novo. O resto (`throttled`, `error:*`) volta na próxima consulta.

## Variáveis de ambiente

| Nome | Padrão | Significado |
| --- | --- | --- |
| `INTAKE_SECRET` | obrigatória | segredo do HMAC do webhook |
| `INTAKE_ARGO_SERVER` | obrigatória | endereço gRPC do Argo Server (`host:porta`) |
| `INTAKE_ARGO_TOKEN` | obrigatória | token da ServiceAccount do adapter |
| `MINIO_ENDPOINT` | obrigatória | endpoint do MinIO |
| `MINIO_ACCESS_KEY` | obrigatória | chave de acesso do MinIO |
| `MINIO_SECRET_KEY` | obrigatória | segredo do MinIO |
| `INTAKE_ADDR` | `:8080` | endereço de escuta HTTP |
| `INTAKE_SIG_HEADER` | `X-Grafana-Alerting-Signature` | cabeçalho da assinatura (não verificado na versão do lab) |
| `INTAKE_TS_HEADER` | `X-Grafana-Alerting-Timestamp` | cabeçalho do timestamp (idem) |
| `INTAKE_REQUIRE_TIMESTAMP` | `true` | exige timestamp e janela de 5 min; ver aviso abaixo |
| `INTAKE_INSTANCE` | `lab` | nome da instância, entra no evento |
| `INTAKE_MAX_BODY` | `262144` | tamanho máximo do corpo, em bytes |
| `INTAKE_MAX_INFLIGHT` | `16` | despachos simultâneos |
| `INTAKE_DAILY_CAP` | `5000` | teto diário de tentativas de despacho; alerta barrado pelo semáforo (`throttled`) não conta |
| `INTAKE_KILL_FILE` | `/etc/intake/flags/kill` | se o arquivo existir, o adapter descarta tudo com 200 |
| `INTAKE_AUDIT_FILE` | vazio | arquivo da auditoria; vazio grava em stdout |
| `INTAKE_NAMESPACE` | `argo` | namespace dos Workflows |
| `INTAKE_TEMPLATE` | `alert-triage` | WorkflowTemplate a submeter |
| `INTAKE_ARGO_INSECURE` | `false` | `true` só pula a verificação do certificado do Argo Server |
| `INTAKE_GITHUB_REPOS` | vazio | repositórios `owner/nome` do CI fixer, separados por vírgula; vazio deixa o poller desligado |
| `INTAKE_GITHUB_TOKEN` | vazio | token só de leitura (`actions:read`), obrigatório com `INTAKE_GITHUB_REPOS` |
| `INTAKE_CI_TEMPLATE` | `ci-fix` | WorkflowTemplate do CI fixer |
| `MINIO_BUCKET` | `alert-payloads` | bucket dos payloads |
| `MINIO_SECURE` | `true` | TLS para o MinIO |

Valor inválido ou variável obrigatória vazia derruba a partida; o erro nunca imprime o valor de um segredo.

## Assinatura HMAC

`hex(HMAC-SHA256(INTAKE_SECRET, "<unix ts>:<corpo>"))` no cabeçalho `INTAKE_SIG_HEADER`, com o `<unix ts>` (segundos) no cabeçalho `INTAKE_TS_HEADER`, como veio. Aceita o prefixo `sha256=`. O timestamp precisa estar a até 5 minutos do relógio do adapter.

Com `INTAKE_REQUIRE_TIMESTAMP=false`, a assinatura passa a ser só `HMAC-SHA256(segredo, corpo)` e **não há janela contra replay**: quem capturar uma requisição válida pode reenviá-la para sempre. É mais fraco; use só se o Grafana da versão do lab não enviar timestamp, e o adapter registra um aviso na partida.

## Auditoria

Uma linha JSON por decisão: `time`, `trace_id`, `event_id`, `decision`, `workflow`, `body_sha256` e `prev_hash`. `prev_hash` é o SHA-256 da linha anterior (zeros na primeira), então adulterar uma linha quebra a seguinte. Nunca grava corpo nem texto do alerta. `audit.Verify` refaz a cadeia. Decisões: `received`, `accepted`, `duplicate`, `throttled`, `dropped:daily_cap`, `dropped:kill_switch`, `rejected:auth`, `rejected:schema`, `rejected:size`, `error:store`, `error:dispatch`, `error:audit`.

## Respostas HTTP

| Código | Quando |
| --- | --- |
| 200 | nenhum alerta novo despachado (só duplicatas ou descartes por teto diário); ou kill switch ligado |
| 202 | ao menos um alerta despachado (`accepted`) |
| 400 | corpo que não é um alerta válido do Grafana, ou interrompido no meio |
| 401 | assinatura inválida, ausente ou timestamp fora da janela |
| 413 | corpo acima de `INTAKE_MAX_BODY` |
| 429 | semáforo cheio para algum alerta do lote (`throttled`); o Grafana reenvia |
| 500 | a auditoria falhou: sem registro, o adapter não confirma |
| 502 | falha no payload store ou no despacho ao Argo |

Em um lote, 502 vence 429, que vence 202.

## Testes e burst

```bash
go vet ./...
go test -race ./...
```

O `burst` dispara a rajada do ADR-0009 contra um adapter de verdade e imprime o resultado em JSON. Flags: `-url` (padrão `http://localhost:8080/v1/grafana`), `-secret` (vazio usa `$INTAKE_SECRET`; prefira a variável), `-n` (500), `-duration` (10s), `-dup` (0.20), `-redeliver` (0.05), `-batch` (1).

```bash
INTAKE_SECRET=... go run ./cmd/burst -url http://localhost:8080/v1/grafana
```

A imagem (`Dockerfile`) traz os dois binários: o adapter é o `ENTRYPOINT` e o `burst` fica em `/usr/local/bin/burst`.

## Limites conhecidos

- Sem circuit breaker: com o Argo fora, cada alerta tenta o despacho até o timeout de 10 s (o mesmo vale para a gravação no MinIO).
- O teto diário conta tentativas de despacho: duplicatas e despachos que falharam gastam uma unidade, alertas `throttled` não, e a contagem zera ao reiniciar o adapter.
- A dedup é só pelo nome do Workflow: se o TTL do Argo apagar o Workflow, o mesmo id despacha de novo.
- A auditoria não faz fsync, e adulterar a última linha é indetectável sem um checkpoint externo do último hash.
- Campos vindos de labels só passam se casarem com o padrão do schema: `fingerprint` é hex (`^[0-9a-f]{1,64}$`, mais estrito que o schema), `service` e `environment` são slugs; `rule_id` (letras, dígitos e `. _ : = -`), `metric` e `unit` aceitam qualquer token que o padrão deles permite, então um token curto e hostil ali chega ao evento.
- Lacuna do `rule_name`: texto que casa com o padrão do contrato passa para o evento e para o prompt do modelo. Decisão D-44 pendente com o Rafa.
- O TLS com o Argo Server está sempre ligado; `INTAKE_ARGO_INSECURE=true` só pula a verificação do certificado.
- Poller: uma página de 100 execuções por consulta, e só as criadas na última hora. O re-run de uma execução criada antes disso não dispara o agente. A memória do que já foi enviado se perde ao reiniciar; aí a dedup é a do nome no Argo.
- Poller sem prova de ponta a ponta: testado contra respostas gravadas, com a forma da API e dados sintéticos. O `ci-fix` WorkflowTemplate ainda não existe no `agent-workflows`.

## Pendências

- Os digests das bases do `Dockerfile` foram lidos do Docker Hub e do gcr.io em 2026-12-06; a imagem foi construída e testada numa sessão em 2026-12-09 (185 MB) e rodou no ensaio em k3d de 2026-12-10. Falta publicar (`v0.1.0`, workflow de release).

## Contexto

Este repositório faz parte do laboratório open-eda-labs: workflows agênticos disparados por eventos, com Argo Workflows e padrões abertos. Cada peça trocável é um repositório que só depende do contrato versionado em `triage-contract` (D-01, D-27).

A fonte da verdade é o [Plano Mestre](https://github.com/open-eda-labs/open-eda-labs.github.io/blob/main/docs/PLANO_MESTRE.md).

As regras do laboratório valem para todos os repositórios e estão no [perfil da organização](https://github.com/open-eda-labs).
