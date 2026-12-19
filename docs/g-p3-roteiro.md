# Roteiro do dia 3 (G-P3): intake-adapter contra o Argo real

O que o Rafa roda no cluster. Tudo com dados sintéticos (D-24). Parâmetros da rajada: ADR-0009 (500 eventos, 10 s, 20% de duplicatas, 5% de reentrega).

O que o `make up` do lab-infra já entrega (`k8s/intake-adapter.yaml`, `k8s/minio.yaml`): o adapter roda no namespace `lab` (os Workflows continuam em `argo`); o Secret `intake-adapter` (chaves `intake-secret`, `minio-access-key`, `minio-secret-key`); o ServiceAccount `intake-adapter` com o Secret `intake-adapter-argo-token`, que o próprio k3s preenche; o Role e o RoleBinding no `argo` (criar `workflows`, ler `workflowtemplates`); o MinIO em `minio.lab.svc:9000` com o bucket `alert-payloads`; o ConfigMap `intake-flags` do kill switch; e a NetworkPolicy. Nada disto se cria à mão aqui.

Atalho registrado, de saída: o Deployment sobe com `INTAKE_ARGO_INSECURE=true` (certificado autoassinado do Argo Server, `shortcut:` no manifest do lab-infra). Todo resultado deste roteiro vale com a verificação do certificado desligada; o ponto 2 da lista "A confirmar" decide se isso fica.

## Pré-requisitos

- Notebook de pé com `make up` feito (k3s, Argo com 2 réplicas do argo-server, MinIO) e `export KUBECONFIG=~/.kube/lab-infra.yaml`.
- Imagem do adapter disponível ao k3s. O Deployment aponta para `ghcr.io/open-eda-labs/intake-adapter` com a tag provisória `pendente` (kustomization do lab-infra), então enquanto a imagem não é publicada ele fica em `ImagePullBackOff`. Para o G-P3, construa e importe local e troque a imagem do Deployment (ou publique pela tag `v0.1.0` e fixe tag e digest no lab-infra):

```bash
docker build -t ghcr.io/open-eda-labs/intake-adapter:dev .
docker save ghcr.io/open-eda-labs/intake-adapter:dev | sudo k3s ctr images import -
kubectl -n lab set image deploy/intake-adapter intake-adapter=ghcr.io/open-eda-labs/intake-adapter:dev
kubectl -n lab rollout status deploy/intake-adapter
```

  O `set image` diverge do kustomize: o próximo `make up` volta à tag `pendente`. Quando a imagem for publicada, troque `newTag` e `digest` no `k8s/kustomization.yaml` do lab-infra.
- WorkflowTemplate `alert-triage` no namespace `argo` (é onde os Workflows nascem e o Role do adapter vale): o template real do `agent-workflows` (`kubectl -n argo apply -f workflows/rbac.yaml -f workflows/alert-triage.yaml`, mais o Secret `slack-webhook` com a chave `url`; ver o README de lá). Ele aceita `event-id`, `dataref`, `event-ref` e `traceparent`. Sem modelo alcançável a triagem publica `failed (model_error)`, o que não afeta o G-P3.

- O segredo HMAC que o `make up` gerou, para assinar os testes e para o contact point do Grafana (nada disto vai ao Git):

```bash
SECRET=$(kubectl -n lab get secret intake-adapter -o jsonpath='{.data.intake-secret}' | base64 -d)
```

Sem `INTAKE_AUDIT_FILE`, a auditoria sai no stdout e se lê com `kubectl -n lab logs`. O root do contêiner é somente leitura: para gravar em arquivo seria preciso montar um `emptyDir` no Deployment, o que o lab-infra não faz.

## Passos

### 1. Conferir o adapter e abrir o acesso

A NetworkPolicy do adapter só admite entrada de pods rotulados `app=grafana`. Do notebook, o `port-forward` chega ao pod pelo kubelet e é o caminho deste roteiro (a presunção de que ele não passa pela política nunca foi observada; se a conexão for recusada, rode os comandos de um pod de teste rotulado `app=grafana` no namespace `lab`, ver o passo 3).

```bash
kubectl -n lab get deploy,svc,pod -l app=intake-adapter
kubectl -n lab port-forward svc/intake-adapter 8080:8080 &
curl -si localhost:8080/healthz | head -1
```

Esperado: `HTTP/1.1 200 OK`. Se o pod cair na partida, `kubectl -n lab logs deploy/intake-adapter` diz qual variável falta.

### 2. Um webhook assinado, depois o Grafana

Com curl e openssl (o corpo precisa ser um webhook do Grafana válido; use um exemplo sintético do repositório, `internal/normalize/testdata`):

```bash
BODY=$(cat internal/normalize/testdata/grafana-firing.json)
TS=$(date +%s)
SIG=$(printf '%s:%s' "$TS" "$BODY" | openssl dgst -sha256 -hmac "$SECRET" -hex | awk '{print $NF}')
curl -si localhost:8080/v1/grafana \
  -H "X-Grafana-Alerting-Timestamp: $TS" \
  -H "X-Grafana-Alerting-Signature: $SIG" \
  --data-binary "$BODY" | head -1 | tee /tmp/passo2-1.txt
```

Esperado: `202`. Repetir o mesmo comando: `200` (duplicata); o adapter confere o timestamp, então gere `TS` e `SIG` de novo se passar de 5 minutos. Depois, no Grafana (namespace `lab`), crie um contact point de webhook para `http://intake-adapter.lab.svc:8080/v1/grafana` com o mesmo segredo (`$SECRET`) e dispare o teste. Veja a auditoria e o Workflow:

```bash
kubectl -n lab logs deploy/intake-adapter | grep prev_hash | tail -5 | tee /tmp/passo2-audit.txt
kubectl -n argo get wf | tee /tmp/passo2-wf.txt
```

### 3. Rajada pelo port-forward

O `burst` é um binário do próprio repositório; rode-o do notebook, com o port-forward do passo 1 aberto:

```bash
INTAKE_SECRET="$SECRET" go run ./cmd/burst -url http://localhost:8080/v1/grafana \
  -n 500 -duration 10s -dup 0.20 -redeliver 0.05 | tee /tmp/burst1.json
```

O JSON traz `sent`, `accepted`, `duplicate`, `failed`, `p95_ms`; `lost` e `duplicate_workflows` ficam nulos: o passo 4 os calcula. Anote a hora de início. O port-forward entra no caminho do `p95_ms`: registre isso na tabela. Alternativa sem port-forward: um pod no namespace `lab` rotulado `app=grafana` rodando `/usr/local/bin/burst` da imagem do adapter. O namespace aplica o PodSecurity `restricted`, então o `kubectl run` precisa do `securityContext` por `--overrides` (o mesmo do item 8 de "A confirmar"); sem ele o pod é recusado com `violates PodSecurity "restricted:latest"`.

### 4. Comparar o cliente, a auditoria e o Argo

```bash
kubectl -n lab logs deploy/intake-adapter | grep prev_hash | tee /tmp/audit1.jsonl > /dev/null
{
echo "linhas de auditoria:   $(wc -l < /tmp/audit1.jsonl)"
echo "ids distintos recebidos: $(jq -r 'select(.decision=="received").event_id' /tmp/audit1.jsonl | sort -u | wc -l)"
echo "decisões accepted:       $(jq -r 'select(.decision=="accepted").event_id' /tmp/audit1.jsonl | wc -l)"
echo "Workflows no Argo:      $(kubectl -n argo get wf -o name | wc -l)"
} | tee /tmp/passo4.txt
```

Critérios: Workflows == ids distintos aceitos (nenhuma perda, nenhum Workflow duplicado); `accepted` + `duplicate` cobre todo `received`; nenhuma linha `error:*`. Confira também que as duplicatas viraram `duplicate` e não segundo Workflow:

```bash
jq -r 'select(.decision=="accepted").workflow' /tmp/audit1.jsonl | sort | uniq -d | wc -l   # esperado: 0
```

Limpe os Workflows entre rodadas (`kubectl -n argo delete wf --all`) e reinicie o adapter (`kubectl -n lab rollout restart deploy/intake-adapter`, e refaça o port-forward), que zera o teto diário.

### 5. Derrubar uma réplica do argo-server durante a rajada

Em dois terminais: inicie a rajada (passo 3) e, 3 a 4 segundos depois, no outro:

```bash
kubectl -n argo get pod | grep argo-server
kubectl -n argo delete pod <um-pod-do-argo-server> --wait=false
```

Apague só um dos dois pods. Repita o passo 4. Esperado: eventuais `error:dispatch` na auditoria durante a queda (resposta 502 ao cliente), e nenhum Workflow duplicado; confira se os ids com 502 chegam a ter Workflow (o Grafana real reenviaria, o burst só reenvia a fração `-redeliver`). Se houver perda, anote quais ids e o código recebido pelo cliente. Cada falha de despacho também deixa uma linha de log com `event_id` e o código gRPC (`kubectl -n lab logs deploy/intake-adapter | grep 'despacho falhou' | tee /tmp/passo5-logs.txt`). Lembrete: não há circuit breaker, então os alertas do intervalo da queda pagam o timeout de 10 s de cada chamada ao Argo.

### 6. Modo síncrono e `--event-async-dispatch`

Este adapter chama `SubmitWorkflow` do Argo Server, que cria o Workflow na própria chamada: a resposta só volta depois da criação. A flag `--event-async-dispatch` do Argo vale para o endpoint de eventos (`/api/v1/events`), que este adapter não usa, e portanto não se aplica aqui. O que medir no lugar:

- `p95_ms` do burst com 1 réplica de argo-server e com 2;
- o tempo de resposta do adapter durante a queda de réplica (passo 5);
- se o semáforo (`INTAKE_MAX_INFLIGHT=16`) satura: conte as linhas `throttled` na auditoria e o 429 no burst. Repita com `INTAKE_MAX_INFLIGHT=4` e `64` para ver o efeito (`kubectl -n lab set env deploy/intake-adapter INTAKE_MAX_INFLIGHT=4`; o próximo `make up` desfaz).

## A confirmar no cluster

1. **Código gRPC de colisão de nome no Argo v4.1.6.** Esperado `AlreadyExists`; o mapeamento passa por `httpToStatusError` e não tem trace. Como confirmar: rode o passo 2 duas vezes e veja `duplicate` na segunda linha da auditoria, sem `error:dispatch`. Se aparecer `error:dispatch`, o log `despacho falhou` traz o `event_id` e o código gRPC real (`kubectl -n lab logs deploy/intake-adapter | grep 'despacho falhou'`); ajuste o mapeamento em `internal/dispatch`.
2. **TLS e InsecureSkipVerify contra o Argo Server do lab-infra.** O manifest já sobe com `INTAKE_ARGO_INSECURE=true` (atalho registrado). Confirme que o certificado é mesmo autoassinado e que o TLS está ligado: `kubectl -n argo port-forward svc/argo-server 2746:2746 &` e `openssl s_client -connect localhost:2746 </dev/null | tee /tmp/tls.txt`. Para testar sem o atalho: `kubectl -n lab set env deploy/intake-adapter INTAKE_ARGO_INSECURE=false` e repetir o passo 2; erro de certificado em `error:dispatch` confirma o autoassinado. Decida entre manter `true` (só no lab) e montar a CA; o `make up` volta ao `true`.
3. **Cabeçalhos HMAC reais do Grafana e se há timestamp.** Contact point de teste apontando para um pod de eco que imprima os cabeçalhos. No Grafana 13 o teste de contact point saiu de `/api/alertmanager/grafana/config/api/v1/receivers/test` (agora responde que o endpoint foi removido) e vai para `POST /apis/notifications.alerting.grafana.app/v1beta1/namespaces/default/receivers/<nome em base64>/test`. Compare com `INTAKE_SIG_HEADER` e `INTAKE_TS_HEADER` e com o esquema `<ts>:<corpo>`. Se o Grafana não enviar timestamp, `INTAKE_REQUIRE_TIMESTAMP=false` é o único caminho e fica sem janela contra replay: registre como risco.
4. **Rótulos e `values` num webhook real do Grafana.** No mesmo eco, confira `__alert_rule_uid__`, `rule_id`, `alertname`, `service`, `environment`, `severity`, o formato de `values` (objeto, nulo ou ausente) e se o `fingerprint` é hex (o adapter rejeita o que não for) contra o que `internal/normalize` espera. Corpo real que o adapter rejeitar aparece como `rejected:schema`.
5. **Política de TTL e arquivo do Argo e o efeito na dedup.** `kubectl -n argo get cm workflow-controller-configmap -o yaml` (campos `ttlStrategy`, `persistence`, `archive`). Se o TTL apaga o Workflow antes de a janela de reentrega do Grafana acabar, o mesmo id despacha de novo. Teste: apague o Workflow do passo 2 e reenvie o mesmo corpo; espera-se um novo `accepted`, o que confirma o limite.
6. **Bucket e credenciais do MinIO.** `kubectl -n lab logs deploy/intake-adapter` sem `error:store` após o passo 2, e o objeto presente: `kubectl -n lab port-forward svc/minio 9000:9000 &` e `mc ls <alias>/alert-payloads`. O adapter usa o próprio usuário, só com `PutObject` no bucket (Job `minio-users` do lab-infra).
7. **Os logs do adapter mostram `event_id` e código gRPC.** Provoque uma falha (passo 5, ou `kubectl -n argo scale deploy/argo-server --replicas=0` por alguns segundos e um webhook) e confira que as linhas `despacho falhou` e `payload não gravado` trazem `event_id` e `code` (por exemplo `Unavailable` ou `DeadlineExceeded`), sem mensagem de erro nem texto do alerta. Depois, `kubectl -n argo scale deploy/argo-server --replicas=2`.
8. **A NetworkPolicy do adapter.** O port-forward do passo 1 funciona com a política que só admite `app=grafana`? Um pod sem esse rótulo é recusado? O namespace aplica o PodSecurity `restricted`, por isso o `securityContext` vai por `--overrides`:

```bash
O='{"spec":{"securityContext":{"runAsNonRoot":true,"runAsUser":65534,"seccompProfile":{"type":"RuntimeDefault"}},"containers":[{"name":"t","image":"curlimages/curl:8.23.0@sha256:3fb7e13e5d179a845c97d78204f3f1064d1907037f26a3ebf91710571151fd93","command":["curl","-m","5","-si","http://intake-adapter.lab.svc:8080/healthz"],"securityContext":{"allowPrivilegeEscalation":false,"capabilities":{"drop":["ALL"]}}}]}}'
kubectl -n lab run teste --rm -i --restart=Never --image=curlimages/curl:8.23.0 --overrides="$O"
kubectl -n lab run teste --labels=app=grafana --rm -i --restart=Never --image=curlimages/curl:8.23.0 --overrides="$O"
```

  O primeiro deve falhar (no ensaio, `Connection refused`: o kube-router do k3s rejeita em vez de descartar); o segundo deve dar 200.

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
| Bucket e objeto no MinIO | a registrar | |
| Logs do adapter mostram `event_id` e código gRPC, sem texto do alerta | sim | |
| NetworkPolicy: pod sem `app=grafana` recusado | recusado | |

## Ensaio em k3d (2026-12-10, sem valor de gate)

Fora do ambiente-alvo: k3d v1.37.2 na sessão cloud, `make up` do lab-infra, imagens locais, um nó só, template `alert-triage` real sem modelo. Serve para achar defeito no roteiro e no código antes do dia 3; os números oficiais saem do ultrabook.

| Critério | Ensaio |
| --- | --- |
| Rajada sem falha do cliente (`failed`) | 0 em 5 rodadas de 525 envios |
| Workflows == ids distintos aceitos | 400 == 400 em todas |
| Workflows duplicados | 0 |
| Eventos perdidos | 0 |
| `p95_ms`, 2 réplicas, pelo port-forward | 76 (primeira rodada, adapter recém-reiniciado) e 22 |
| `p95_ms`, 1 réplica | 16 |
| Perda na queda de uma réplica | 0; nenhum `error:dispatch`; 1 `throttled` reenviado pelo cliente |
| Linhas `error:*` (rodada limpa) | 0 |
| `throttled` com `INTAKE_MAX_INFLIGHT` 4, 16 e 64 | 29 (p95 40 ms), 0 a 1, 0 |
| Código de colisão de nome | `AlreadyExists` (a dedup é só pelo nome: a segunda entrega deu `duplicate` sem `error:dispatch`) |
| TLS com o Argo Server | TLS 1.3, autoassinado (`O = ArgoProj`); com `INTAKE_ARGO_INSECURE=false`, `error:dispatch` e `code: Unavailable` |
| Cabeçalhos HMAC do Grafana / timestamp | Grafana 13.0.2 manda `X-Grafana-Alerting-Signature` (hex, sem `sha256=`) e `X-Grafana-Alerting-Timestamp`; assinatura aceita pelo adapter |
| Rótulos e `values` do corpo real | rótulos da regra mais `alertname` e `grafana_folder`; `values` objeto (`{"A": 1}`); fingerprint hex de 16. Não vem `__alert_rule_uid__`: sem o rótulo `rule_id` na regra, o corpo cai em `rejected:schema` (o teste de contact point, sem `rule_id`, caiu). Uma regra real com `rule_id` virou Workflow |
| TTL do Argo e dedup | ConfigMap do controller vazio e nenhum `ttlStrategy` nos templates: Workflows ficam até alguém apagar. Apagado, o mesmo id volta a despachar (`202`) |
| Bucket e objeto no MinIO | objetos em `events/` e `grafana/`; com o MinIO fora, `error:store` e log `payload não gravado` com `code: DeadlineExceeded` |
| Logs com `event_id` e código, sem texto do alerta | sim (`despacho falhou` e `payload não gravado`) |
| NetworkPolicy: pod sem `app=grafana` recusado | recusado (`Connection refused`); com o rótulo, 200; o port-forward passa |

