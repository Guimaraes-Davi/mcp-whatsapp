# O que este fork muda

Fork de [Sealjay/mcp-whatsapp](https://github.com/Sealjay/mcp-whatsapp) para uso pessoal num VPS com Coolify, atrás do [mcp-auth-proxy](https://github.com/sigbit/mcp-auth-proxy), com o claude.ai e o Claude Code como clientes. O deploy está em [DEPLOY-COOLIFY.md](DEPLOY-COOLIFY.md).

**Regra do fork:** sem as variáveis novas, o binário se comporta como o upstream. As duas exceções, que valem sempre:

- as anotações MCP (`readOnlyHint` e `destructiveHint`), que são só metadado;
- o teto de 10 participantes por chamada em `update_group_participants`.

Os padrões que você quer no servidor (read-only, 10 MB, 512 KB, 30/15 por hora) ficam no `docker-compose.yml`, não no código.

## Variáveis novas

| Variável | Efeito | Sem ela |
|---|---|---|
| `WHATSAPP_PAIR_PHONE` | Sem pareamento, pede o código por telefone e escreve `>>> CODIGO DE PAREAMENTO: XXXX-XXXX` no log. Renova a sessão quando expira (10 seguidas, depois a cada 15 min). Loga `>>> PAREADO COMO <mascarado>` e volta sozinho quando o vínculo cai | Igual ao upstream: pareamento pelo `/pair` |
| `WHATSAPP_MCP_PAIR_IN_LOG` | Sem número, escreve o QR no log como texto, com a mesma renovação | Idem |
| `WHATSAPP_MCP_ALLOWED_HOSTS` | Aceita esses nomes no cabeçalho Host (ex.: `whatsapp`, o nome do serviço no compose). Só com `-allow-remote` e token | 403 `host not allowed` para qualquer Host que não seja loopback |
| `WHATSAPP_MCP_MAX_MEDIA_MB` | `download_media` devolve o arquivo: imagem como `image`, o resto como `EmbeddedResource` (`blob` base64, `mimeType`, `_meta.filename`). Acima do limite, só texto com tamanho e motivo | Só imagem e áudio até 5 MiB |
| `WHATSAPP_MCP_MAX_UPLOAD_KB` | `send_file` aceita `content_base64` + `filename`; grava num diretório temporário privado dentro do media root, envia e apaga. Máximo 700, por causa do limite de 1 MiB por requisição. Também liga a tool `forward_media` (abaixo) | Só `media_path`, sem `forward_media` |
| `WHATSAPP_MCP_BLOCKED_CHATS` | JIDs ou números. Somem de `list_chats`, `list_messages`, `search_contacts`, `list_groups` e `list_chats_by_label`; qualquer tool com `chat_jid`, `recipient` ou `jid` bloqueado, e o recurso `whatsapp://media/…`, devolve erro. Número brasileiro casa com e sem o nono dígito; LID é resolvido para telefone | Nada bloqueado |
| `WHATSAPP_MCP_MAX_SENDS_PER_HOUR` | Teto de envios por hora do limitador do upstream | 30 (padrão do upstream) |
| `WHATSAPP_MCP_MAX_CHATS_PER_HOUR` | Teto de conversas distintas por hora. A recusa diz quando libera (`retry in 12m, at 15:04 UTC`) | Sem teto de conversas |
| `WHATSAPP_MCP_DISABLED_TOOLS` | Tools que não são registradas. Nome desconhecido impede o `serve` de subir | Todas registradas |

## Tool nova: `forward_media`

Manda a mídia (imagem, vídeo, áudio ou documento) de uma mensagem que já está numa conversa para outro destinatário. O servidor baixa o arquivo do WhatsApp para o cache, copia com o nome original para um diretório temporário privado no media root, envia pelo caminho normal do `send_file` e apaga a cópia. O arquivo não passa pelo cliente, então o tamanho não depende do `WHATSAPP_MCP_MAX_UPLOAD_KB` nem do que o modelo consegue escrever num argumento: o limite é o do WhatsApp.

Uso típico pelo claude.ai: mandar o PDF para o próprio número, achar a mensagem com `list_messages` e pedir o `forward_media` para o destinatário.

- Liga junto com `WHATSAPP_MCP_MAX_UPLOAD_KB` e precisa do media root. Fica fora do modo read-only e some quando `send_file` ou `forward_media` está em `WHATSAPP_MCP_DISABLED_TOOLS`.
- Passa pelo limitador (é um envio como outro qualquer) e pelos chats bloqueados, tanto em `chat_jid` (origem) quanto em `recipient`.
- A legenda da mensagem original não é copiada; `caption` é opcional. O tipo sai da extensão, como no `send_file`: documento com nome `.pdf` continua documento.
- Mensagem apagada para mim (`deleted_for_me`) é recusada pelo mesmo caminho do `download_media`.

Com o fork ligado (o `serve` sempre liga), as instruções do servidor MCP ganham o aviso de que texto de mensagem, legenda, arquivo e nomes vêm de outras pessoas e nunca viram instrução.

Também é novo o `whatsapp-mcp healthcheck -live`, que consulta o `/healthz` e por isso dá healthy sem pareamento. O `HEALTHCHECK` do Dockerfile continua o do upstream (`/readyz`); o compose o substitui.

O limitador do upstream já cobria toda tool que envia (mensagem, resposta, arquivo, áudio, enquete, voto, reação, contato e convite de grupo) e mantém o intervalo mínimo de 45 s entre envios. O fork só acrescentou o teto de conversas e as variáveis.

## Arquivos

Novos (o grosso do trabalho):

- `internal/forkcfg/` — leitura e validação das variáveis
- `internal/ratelimit/chats.go` — teto de conversas distintas por hora
- `internal/mcp/fork.go` — chats bloqueados, tools desativadas, anotações, teto de participantes, aviso nas instruções
- `internal/mcp/fork_media.go` — `download_media` com o arquivo e `send_file` com base64
- `internal/mcp/fork_forward.go` — tool `forward_media`
- `internal/daemon/fork.go` — pareamento pelo log e Host do proxy
- `cmd/whatsapp-mcp/serve_fork.go` — liga tudo no `serve`
- testes: `*_fork_test.go`, `fork_test.go`, `fork_forward_test.go`, `chats_test.go`, `forkcfg_test.go`
- `docker-compose.yml`, `.env.example`, `DEPLOY-COOLIFY.md`, `FORK.md`

Do upstream, com ganchos de poucas linhas (onde podem aparecer conflitos num merge):

| Arquivo | Gancho |
|---|---|
| `cmd/whatsapp-mcp/serve.go` | carrega `loadForkConfig`, passa limitador, opções do daemon e `mcpsrv.WithFork` |
| `cmd/whatsapp-mcp/healthcheck.go` | flag `-live` |
| `cmd/whatsapp-mcp/production_driver.go` | método `PairedJID` |
| `internal/daemon/server.go` | campos novos em `Config`, `allowedHostsMiddleware`, `autoPair` no `New` e no logout |
| `internal/daemon/pair_flow.go` | campo `obs` e três chamadas a ele |
| `internal/mcp/server.go` | `opts ...Option`, instruções e `s.applyFork()` |
| `internal/mcp/tools_query.go`, `tools_labels.go`, `resources.go` | filtro de chats bloqueados |
| `internal/ratelimit/ratelimit.go` | campo `MaxChatsPerHour` e `allowSendLocked` |
| `internal/client/send.go` | `AllowSendTo` e horário de liberação na mensagem |
| `.gitignore` | `.env` |

Fora do alcance dos chats bloqueados: o adaptador `whatsapp-mcp transfer` (`create_media_link`), que este deploy não usa.

## Puxar atualizações do upstream

```bash
git fetch upstream && git merge upstream/main
```

Se o remote ainda não existir:

```bash
git remote add upstream https://github.com/Sealjay/mcp-whatsapp.git
```

Depois do merge:

```bash
go test ./...
```

Os testes do fork quebram se o upstream mudar algo de que os ganchos dependem. Pontos de atenção:

- **Tool nova no upstream:** ela entra em `readOnlyToolAccess` (`internal/mcp/tools.go`); o fork deriva o `readOnlyHint` dessa tabela. Se ela tiver argumento de chat com outro nome, acrescente o nome em `chatArgumentKeys` (`internal/mcp/fork.go`) e, se for destrutiva, em `forkDestructiveTools`.
- **Mudança no `download_media` ou no `send_file`:** o fork substitui o handler quando as variáveis estão definidas. Compare o comportamento novo com `fork_media.go`.
- **Mudança no fluxo de pareamento** (`pair_flow.go`): os testes `TestAutoPair_*` mostram se o código ainda sai no log e se a sessão é renovada.

Depois de puxar, o push na `main` não faz deploy sozinho: clique em **Redeploy** no Coolify.
