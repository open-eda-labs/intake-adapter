# Roteiro do dia 3 (G-P3): intake-adapter contra o Argo real

O que o Rafa roda no cluster. Tudo com dados sintéticos (D-24). Parâmetros da rajada: ADR-0009 (500 eventos, 10 s, 20% de duplicatas, 5% de reentrega). Nomes de Service, Secret e arquivos abaixo são sugestões: ajuste ao que o lab-infra tiver.

## Pré-requisitos

- Ultrabook de pé com `make up` (k3s, Argo com 2 réplicas do argo-server, MinIO).
- Imagem do adapter construída e disponível ao k3s (`docker build -t intake-adapter:dev .` e importar no k3s; a imagem ainda não foi construída em lugar nenhum, ver README, "Pendências").
- Bucket no MinIO (`alert-payloads`, ou o valor de `MINIO_BUCKET`) e credenciais próprias do adapter.
- WorkflowTemplate `alert-triage` no namespace `argo`, ou um substituto que não faz nada, com o nome em `INTAKE_TEMPLATE`. Ele precisa aceitar os parâmetros `event-id`, `dataref` e `traceparent`. Exemplo de substituto, já com o nome `alert-triage` do Secret abaixo (o template real, construído depois no agent-workflows, o substitui sob o mesmo nome):

```bash
kubectl -n argo apply -f - <<'YAML'
apiVersion: argoproj.io/v1alpha1
kind: WorkflowTemplate
metadata:
  name: alert-triage
spec:
  entrypoint: main
  arguments:
    parameters: [{name: event-id}, {name: dataref}, {name: traceparent}]
  templates:
    - name: main
      container:
        image: busybox:1.37
        command: [echo, "{{workflow.parameters.event-id}}"]
YAML
```

- ServiceAccount do adapter com permissão de criar Workflows no namespace `argo`, e seu token:

```bash
kubectl -n argo create token intake-adapter --duration=24h > /tmp/argo-token
```

- Secret com o ambiente do adapter (nada disto vai ao Git):

```bash
kubectl -n argo create secret generic intake-adapter-env \
  --from-literal=INTAKE_SECRET="$(openssl rand -hex 32)" \
  --from-literal=INTAKE_ARGO_SERVER="argo-server.argo.svc:2746" \
  --from-literal=INTAKE_ARGO_TOKEN="$(cat /tmp/argo-token)" \
  --from-literal=INTAKE_TEMPLATE="alert-triage" \
  --from-literal=MINIO_ENDPOINT="minio.<ns>.svc:9000" \
  --from-literal=MINIO_ACCESS_KEY="<chave>" \
  --from-literal=MINIO_SECRET_KEY="<segredo>" \
  --from-literal=MINIO_SECURE="false" \
  --from-literal=INTAKE_ARGO_INSECURE="true"
```

`INTAKE_ARGO_INSECURE=true` só vale se o Argo Server do lab usa certificado autoassinado (ponto 2 da lista abaixo). Sem `INTAKE_AUDIT_FILE`, a auditoria sai no stdout e se lê com `kubectl logs`; para arquivo, monte um `emptyDir` e defina a variável (a imagem não tem shell: leia com `kubectl debug`).

## Passos

### 1. Aplicar os manifestos

Deployment (1 réplica; o teto diário e o semáforo são por processo) e Service `intake-adapter` na porta 8080, usando `envFrom` do Secret acima, em `argo`.

```bash
kubectl -n argo apply -f <manifestos do adapter>
kubectl -n argo rollout status deploy/intake-adapter
kubectl -n argo port-forward svc/intake-adapter 8080:8080 &
curl -si localhost:8080/healthz | head -1
```

Esperado: `HTTP/1.1 200 OK`. Se o pod cair na partida, `kubectl -n argo logs deploy/intake-adapter` diz qual variável falta.

### 2. Um webhook assinado, depois o Grafana

Com curl e openssl (o corpo precisa ser um webhook do Grafana válido; use um exemplo sintético do repositório, `internal/normalize/testdata`):

```bash
SECRET=$(kubectl -n argo get secret intake-adapter-env -o jsonpath='{.data.INTAKE_SECRET}' | base64 -d)
BODY=$(cat internal/normalize/testdata/grafana-firing.json)
TS=$(date +%s)
SIG=$(printf '%s:%s' "$TS" "$BODY" | openssl dgst -sha256 -hmac "$SECRET" -hex | awk '{print $NF}')
curl -si localhost:8080/v1/grafana \
  -H "X-Grafana-Alerting-Timestamp: $TS" \
  -H "X-Grafana-Alerting-Signature: $SIG" \
  --data-binary "$BODY" | head -1
```

Esperado: `202`. Repetir o mesmo comando: `200` (duplicata). Depois, no Grafana, crie um contact point de webhook para `http://intake-adapter.argo.svc:8080/v1/grafana` com o segredo e dispare o teste. Veja a auditoria e o Workflow:

```bash
kubectl -n argo logs deploy/intake-adapter | grep prev_hash | tail -5
kubectl -n argo get wf
```

### 3. Rajada dentro do cluster

O `burst` está na mesma imagem. Rodar de dentro evita o port-forward no caminho:

```bash
kubectl -n argo run burst --rm -i --restart=Never --image=intake-adapter:dev \
  --env=INTAKE_SECRET="$SECRET" --command -- \
  /usr/local/bin/burst -url http://intake-adapter:8080/v1/grafana \
  -n 500 -duration 10s -dup 0.20 -redeliver 0.05 | tee /tmp/burst1.json
```

O JSON traz `sent`, `accepted`, `duplicate`, `failed`, `p95_ms`; `lost` e `duplicate_workflows` ficam nulos: o passo 4 os calcula. Anote a hora de início.

### 4. Comparar o cliente, a auditoria e o Argo

```bash
kubectl -n argo logs deploy/intake-adapter | grep prev_hash > /tmp/audit1.jsonl
echo "linhas de auditoria:   $(wc -l < /tmp/audit1.jsonl)"
echo "ids distintos recebidos: $(jq -r 'select(.decision=="received").event_id' /tmp/audit1.jsonl | sort -u | wc -l)"
echo "decisões accepted:       $(jq -r 'select(.decision=="accepted").event_id' /tmp/audit1.jsonl | wc -l)"
echo "Workflows no Argo:      $(kubectl -n argo get wf -o name | wc -l)"
```

Critérios: Workflows == ids distintos aceitos (nenhuma perda, nenhum Workflow duplicado); `accepted` + `duplicate` cobre todo `received`; nenhuma linha `error:*`. Confira também que as duplicatas viraram `duplicate` e não segundo Workflow:

```bash
jq -r 'select(.decision=="accepted").workflow' /tmp/audit1.jsonl | sort | uniq -d | wc -l   # esperado: 0
```

Limpe os Workflows entre rodadas (`kubectl -n argo delete wf --all`) e reinicie o adapter, que zera o teto diário.

### 5. Derrubar uma réplica do argo-server durante a rajada

Em dois terminais: inicie a rajada (passo 3) e, 3 a 4 segundos depois, no outro:

```bash
kubectl -n argo get pod | grep argo-server
kubectl -n argo delete pod <um-pod-do-argo-server> --wait=false
```

Apague só um dos dois pods. Repita o passo 4. Esperado: eventuais `error:dispatch` na auditoria durante a queda (resposta 502 ao cliente), e nenhum Workflow duplicado; confira se os ids com 502 chegam a ter Workflow (o Grafana real reenviaria, o burst só reenvia a fração `-redeliver`). Se houver perda, anote quais ids e o código recebido pelo cliente. Lembrete: não há circuit breaker, então os alertas do intervalo da queda pagam o timeout.

### 6. Modo síncrono e `--event-async-dispatch`

Este adapter chama `SubmitWorkflow` do Argo Server, que cria o Workflow na própria chamada: a resposta só volta depois da criação. A flag `--event-async-dispatch` do Argo vale para o endpoint de eventos (`/api/v1/events`), que este adapter não usa, e portanto não se aplica aqui. O que medir no lugar:

- `p95_ms` do burst com 1 réplica de argo-server e com 2;
- o tempo de resposta do adapter durante a queda de réplica (passo 5);
- se o semáforo (`INTAKE_MAX_INFLIGHT=16`) satura: conte as linhas `throttled` na auditoria e o 429 no burst. Repita com `INTAKE_MAX_INFLIGHT=4` e `64` para ver o efeito.

## A confirmar no cluster

1. **Código gRPC de colisão de nome no Argo v4.1.6.** Esperado `AlreadyExists`; o mapeamento passa por `httpToStatusError` e não tem trace. Como confirmar: rode o passo 2 duas vezes e veja `duplicate` na segunda linha da auditoria, sem `error:dispatch`. Se aparecer `error:dispatch`, capture o erro real com `kubectl -n argo logs deploy/intake-adapter` e ajuste o mapeamento em `internal/dispatch`.
2. **TLS e InsecureSkipVerify contra o Argo Server do lab-infra.** Primeiro sem `INTAKE_ARGO_INSECURE`: se a partida ou o despacho falhar com erro de certificado, o certificado é autoassinado. Decida entre `INTAKE_ARGO_INSECURE=true` (só no lab) e montar a CA. Confirme que o TLS está de fato ligado: `openssl s_client -connect argo-server.argo.svc:2746 </dev/null`.
3. **Cabeçalhos HMAC reais do Grafana e se há timestamp.** Contact point de teste apontando para um `nc -l` ou um pod de eco que imprima os cabeçalhos. Compare com `INTAKE_SIG_HEADER` e `INTAKE_TS_HEADER` e com o esquema `<ts>:<corpo>`. Se o Grafana não enviar timestamp, `INTAKE_REQUIRE_TIMESTAMP=false` é o único caminho e fica sem janela contra replay: registre como risco.
4. **Rótulos e `values` num webhook real do Grafana.** No mesmo eco, confira `__alert_rule_uid__`, `rule_id`, `alertname`, `service`, `environment`, `severity` e o formato de `values` (objeto, nulo ou ausente) contra o que `internal/normalize` espera. Corpo real que o adapter rejeitar aparece como `rejected:schema`.
5. **Política de TTL e arquivo do Argo e o efeito na dedup.** `kubectl -n argo get cm workflow-controller-configmap -o yaml` (campos `ttlStrategy`, `persistence`, `archive`). Se o TTL apaga o Workflow antes de a janela de reentrega do Grafana acabar, o mesmo id despacha de novo. Teste: apague o Workflow do passo 2 e reenvie o mesmo corpo; espera-se um novo `accepted`, o que confirma o limite.
6. **Bucket e credenciais do MinIO.** `kubectl -n argo logs deploy/intake-adapter` sem `error:store` após o passo 2, e o objeto presente: `mc ls <alias>/alert-payloads`. Confirme que as credenciais do adapter só escrevem nesse bucket.

## Registro dos resultados

| Critério | Esperado | Medido |
| --- | --- | --- |
| Rajada sem falha do cliente (`failed`) | 0 | |
| Workflows == ids distintos aceitos | igual | |
| Workflows duplicados | 0 | |
| Eventos perdidos (`lost`) | 0 | |
| `p95_ms`, 2 réplicas do argo-server | a registrar | |
| `p95_ms`, 1 réplica | a registrar | |
| Perda na queda de uma réplica | 0 | |
| Linhas `error:*` na auditoria (rodada limpa) | 0 | |
| Linhas `throttled` com `INTAKE_MAX_INFLIGHT=16` | a registrar | |
| Código de colisão de nome | `AlreadyExists` | |
| TLS com o Argo Server | a registrar | |
| Cabeçalhos HMAC do Grafana / timestamp | a registrar | |
| Rótulos e `values` do corpo real | a registrar | |
| TTL do Argo e dedup | a registrar | |
| Bucket e credenciais do MinIO | a registrar | |
