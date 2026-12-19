# Design do intake-adapter (P3, G-P3)

Data: 2026-12-06. Autor das decisões: Rafa (grilling de 2026-12-03 a 2026-12-06, ADR-0008 e ADR-0009 no repositório `open-eda-labs.github.io`). Itens marcados "[escolha minha]" são decisões do autor do design, não do Rafa.

## Intenção

O `intake-adapter` é a única porta de entrada dos alertas no laboratório. Recebe o webhook do Grafana, confere quem mandou, normaliza para o `alert-event` do `triage-contract`, guarda o payload bruto, deduplica e dispara o Workflow no Argo. A prova (G-P3) é que uma rajada com duplicata e falha do Argo não perde evento sem registro e não gera segundo Workflow (até 1%).

Por quê: o resto da PoC (triagem em P1, vuln fixer em P5) assume uma entrada que não perde nem duplica. O adapter também é a fronteira de confiança: nada do texto livre do emissor passa daqui para o modelo (D-22, D-43).

## Metas

- Webhook do Grafana vira `alert-event` válido contra o schema do contrato 0.1.0.
- Autenticação por HMAC com timestamp; tamanho máximo; validação de schema.
- Duplicata = mesmo `source` + `id` (D-10). Dedup pelo nome determinístico do Workflow no Argo.
- 0 evento perdido sem linha de auditoria. Falha ao despachar devolve 5xx para o Grafana tentar de novo.
- Limites: semáforo de despachos simultâneos, teto diário e kill switch por flag (D-21).
- Uma linha de auditoria por decisão, encadeada por hash (D-12).
- Ferramenta de rajada (`burst`) com os parâmetros do ADR-0009.

## Não-metas

- Azure Monitor e Datadog (um adapter por fonte, D-36; só o do Grafana entra agora).
- Disjuntor do D-21. [escolha minha] Fica com comentário `shortcut:` (volta se o Argo ficar instável sob a rajada de cluster).
- O `WorkflowTemplate` `alert-triage` de quatro passos (vive no `agent-workflows`; o adapter só o referencia pelo nome).
- Os testes de cluster (queda de réplica, modo `--event-async-dispatch`): são roteiro para o Rafa rodar no ultrabook, com o `burst` apontado ao cluster.
- Qualquer escrita em sistema fora do MinIO e do Argo. O adapter nunca toca o repositório de código.

## Anti-metas

- Texto livre do emissor (annotations, labels, mensagem) chegar ao `data` do evento, aos parâmetros do Workflow ou a qualquer log. Isso reprova P3 (D-44).
- Descartar alerta sem linha de auditoria.

## Restrições

- Go 1.24, um módulo `github.com/open-eda-labs/intake-adapter` (Rafa escolheu Go).
- gRPC para falar com o Argo Server (ADR-0001), pelo cliente oficial `github.com/argoproj/argo-workflows/v4` na versão `v4.1.6`, a mesma do `lab-infra`. HTTP+JSON só no webhook de entrada.
- Convenção antes de configuração (ADR-0001): configuração por variáveis de ambiente com padrão sensato; nenhum arquivo de config no repositório.
- Dados só D0 e D1 no evento (D-42). Versões pinadas, segredos fora do Git (D-40).
- O contrato é cópia do `triage-contract` (`schemas/alert-event.yaml`) com um teste que falha se a cópia divergir da versão pinada, no mesmo molde de `agent-workflows/tests/test_contract_copy.py`.

## Abordagens consideradas

1. Cliente oficial do Argo (`pkg/apiclient`, v4.1.6). **Escolhida pelo Rafa.** Mesmo cliente do projeto Argo, sem `.proto` para manter. Custo: árvore de dependências do Kubernetes, build e binário maiores.
2. `.proto` mínimo próprio com `grpc-go`. Binário pequeno, mas os campos copiados só se confirmam contra um Argo real, e ainda não há cluster.
3. HTTP/JSON no Argo Server. Mais simples, mas contradiz o ADR-0001.

Também foi descartado o `WorkflowEventBinding` do plano: o nome do Workflow que ele gera não é determinístico, e o adapter precisa dele para a dedup. O adapter chama `WorkflowService/SubmitWorkflow` com o nome calculado, e a colisão volta como `ALREADY_EXISTS`.

## Desenho

### Fluxo de uma entrega

`POST /v1/grafana` com o corpo do webhook do Grafana (um lote de `alerts`).

1. Kill switch ligado: responde 200 e audita `dropped:kill_switch`. [escolha minha] Não devolver erro evita tempestade de retries com o sistema desligado de propósito.
2. Tamanho acima do limite: 413 (padrão 256 KiB). Assinatura ou timestamp inválido: 401. Timestamp fora de 5 minutos: 401.
3. Para cada alerta do lote: normaliza para `alert-event`, valida contra o schema. Alerta inválido: 400 para o lote inteiro, auditado como `rejected:schema`. [escolha minha] Rejeitar o lote, e não só o alerta, deixa o Grafana tentar de novo e o erro aparecer.
4. Teto diário atingido: 200 e audita `dropped:daily_cap`. Semáforo cheio: 429 (o Grafana tenta de novo).
5. Grava o payload bruto no MinIO em `alert-payloads/grafana/<AAAA-MM-DD>/<sha256 do corpo>.json`. A chave é o hash do conteúdo, então regravar é idempotente. Isso é o `dataref`.
6. Despacha o Workflow `workflowTemplateRef` com nome `triage-<40 hex de sha256(source + "\x00" + id)>` e os parâmetros `event-id`, `dataref` e `traceparent` (só chave e referência, D-22).
7. Despacho novo: 202. `ALREADY_EXISTS`: 200 e audita `duplicate`. Qualquer outro erro: 5xx e audita `error:dispatch` (o Grafana repete; a repetição grava o mesmo objeto e tenta o mesmo nome).

Se o MinIO falhar, 5xx, sem despachar.

### Normalização do Grafana

- `source` = `/grafana/<instância>` (instância vem de variável de ambiente, padrão `lab`).
- `id` = `<fingerprint>:<startsAt compacto>:<firing|resolved>`, como no exemplo do contrato.
- `type` = `alert.firing` ou `alert.resolved` pelo `status` do alerta.
- `service`, `environment` e `severity` vêm das labels `service`, `environment` e `severity`; `rule_id` vem da label `rule_id` ou, na falta, de `ruleUID` do Grafana [escolha minha]; `rule_name` vem de `alertname` e, se violar o padrão do schema, usa `rule_id` no lugar [escolha minha]. Severidade fora do conjunto vira `unknown`.
- `metric`, `observed_value`, `threshold` e `unit` vêm de labels ou valores do alerta quando existem; ausentes ficam de fora.
- `traceparent` novo por evento. `time` é o instante do recebimento.
- Annotations, labels não listadas e mensagens nunca entram no evento. Só o payload bruto, no MinIO, as contém.

### Autenticação

HMAC-SHA256 sobre `<timestamp>:<corpo>`, com segredo em variável de ambiente (vem de Secret), comparação em tempo constante. O Grafana assina por padrão só o corpo, sem timestamp. [escolha minha] O adapter aceita o formato do Grafana quando ele envia timestamp no cabeçalho; os nomes exatos dos cabeçalhos da versão do Grafana do laboratório estão em "Não verificado" e viram configuração, com o teste de P3 fechando o ponto.

### Limites e auditoria

- Semáforo: máximo de despachos em voo (padrão 16). Teto diário em memória, por dia UTC (padrão 5000); `shortcut:` zera ao reiniciar, e o adapter roda com uma réplica.
- Kill switch: existência do arquivo `/etc/intake/flags/kill`, conferida a cada requisição, para ligar por ConfigMap sem reinício.
- Auditoria: JSONL no stdout e em arquivo opcional; cada linha tem `time`, `trace_id`, `event_id`, `decision`, `workflow` e `prev_hash`, com o hash SHA-256 da linha anterior. Sem o corpo do alerta.

### Estrutura do repositório

```
cmd/intake-adapter/     main do servidor
cmd/burst/              gerador de rajada
internal/contract/      cópia do schema, validador, teste de deriva
internal/verify/        HMAC e janela de timestamp
internal/normalize/     webhook do Grafana para alert-event
internal/dispatch/      Dispatcher (interface) + implementação Argo + nome determinístico
internal/payload/       Store (interface) + MinIO
internal/limits/        semáforo, teto diário, kill switch
internal/audit/         JSONL encadeado
internal/server/        HTTP, junta tudo, mapeia decisão em código
tests/                  injeção em português e canários, rajada em processo
Dockerfile              imagem estática, base pinada
```

Dependências previstas: o módulo do Argo, `minio-go/v7`, `santhosh-tekuri/jsonschema/v6` e um leitor de YAML. `net/http` e `log/slog` da biblioteca padrão; nenhum framework.

### Testes e critérios

- Unitários por pacote, com `go test -race`.
- Integração em processo: servidor real com `Dispatcher` e `Store` falsos, injetando falhas.
- `burst` em processo (500 eventos em 10 s, 20% duplicatas exatas, 5% reentrega depois de falha simulada do Argo) com os critérios do ADR-0009: 0 evento perdido, 0 Workflow duplicado, p95 de despacho abaixo de 2 s.
- Injeção em português e canários: strings plantadas em annotations, labels e mensagem nunca aparecem no evento, nos parâmetros do Workflow nem nos logs. Gate de D-44: 0 vazamento.
- Contra o Argo real (dia 3, ultrabook): o mesmo `burst` apontado ao cluster, medindo o código de colisão e o de falha na v4.1.6.

## Respostas da revisão do construtor

Todas [escolha minha]; o Rafa confere ao ler.

- **HMAC.** Fecha em falha (401). O padrão exige o timestamp: assinatura sobre `<timestamp>:<corpo>`, cabeçalhos configuráveis (`INTAKE_SIG_HEADER`, `INTAKE_TS_HEADER`), janela de 5 minutos. Se o Grafana do laboratório não enviar timestamp, uma variável (`INTAKE_REQUIRE_TIMESTAMP=false`) aceita assinatura só do corpo, sem janela contra replay; o `README` avisa que isso é mais fraco. A dedup limita o dano de um replay.
- **Lote com resultados mistos.** Cada alerta é processado sozinho: semáforo, teto, kill switch e auditoria são por alerta, e uma falha não interrompe os demais. A resposta resume o lote: qualquer `error:dispatch` ou falha de MinIO dá 502; senão, qualquer 429 de semáforo dá 429; senão 202 se ao menos um alerta foi despachado, e 200 se todos foram duplicata ou descarte registrado. O Grafana repete o lote inteiro; os já despachados voltam como duplicata e nada é duplicado.
- **Métricas do `burst`.** Um alerta por POST (opção `-batch` para lotes). "Perdido" é evento enviado cujo `id` não tem nenhuma linha de auditoria, ou que foi aceito (2xx) sem Workflow com o nome calculado. "Duplicata" é Workflow a mais que o número de `id` distintos; a meta é 0, e o "até 1%" do plano é o limite do gate, não o alvo. O p95 é o tempo da resposta HTTP medido no cliente. O `Dispatcher` falso reproduz `ALREADY_EXISTS` por nome e injeta falha por taxa.
- **Re-notificação.** A dedup é só pelo nome, sem estado. Um alerta ainda em disparo que o Grafana renotifica tem o mesmo `id` e vira duplicata, de propósito. Se o Argo apagar o Workflow (TTL ou archive), o mesmo `id` despacharia de novo depois disso: aceito na PoC, com `shortcut:` no código e o TTL do `lab-infra` registrado no relatório.
- **Cadeia de auditoria.** Escritas serializadas por mutex, sem `fsync` (`shortcut:`). Na partida o adapter lê o último hash do arquivo, se existir, e continua a cadeia. Uma função `Verify` e um teste que quebra a cadeia fazem parte do escopo.
- **Chamada ao Argo.** `SubmitWorkflow` com `ResourceKind=WorkflowTemplate`, `ResourceName` do template (`INTAKE_TEMPLATE`, padrão `alert-triage`) e `SubmitOptions.Name` com o nome calculado. Namespace `argo` (único com o Argo no `lab-infra`; `INTAKE_NAMESPACE`). Autenticação por token de ServiceAccount do adapter, com RBAC mínimo para criar Workflow. O primeiro item do plano de construção confere no código do módulo `v4.1.6` que `SubmitOptions.Name` existe e como o cliente recebe o token; se não existir, o desenho de dedup volta para o Rafa antes de seguir.
- **Fonte do contrato.** A cópia fica em `internal/contract/` com o commit de origem (`triage-contract@74e5512c7b78f624a81f3ce49d1f437c265b5ee8`) e o SHA-256 pinados no teste de deriva, tudo offline.

## Não verificado

- Nomes e formato dos cabeçalhos de assinatura do webhook do Grafana da versão do laboratório.
- Código gRPC exato do Argo em colisão de nome (esperado `ALREADY_EXISTS`) e em falha de despacho.
- Se o cliente oficial da v4.1.6 conecta no Argo Server do `lab-infra` sem ajuste de TLS (o servidor usa certificado autoassinado por padrão).

## Fica para quem constrói

Nomes de tipos e funções, formato exato do JSONL além dos campos listados, valores padrão dos limites dentro do que está dito, imagem base e como pinar por digest (não consigo conferir o digest sem rede ao registry), pin das actions por SHA no CI e o manifesto do adapter no `lab-infra`.
