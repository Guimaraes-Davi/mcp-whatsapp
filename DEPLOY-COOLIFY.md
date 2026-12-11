# Deploy no Coolify (zap)

Passo a passo para subir este fork no VPS da Hostinger com Coolify e ligar o claude.ai e o Claude Code nele. Tudo é feito pelo painel do Coolify; nada aqui pede SSH.

> **Push não é deploy.** Enquanto o recurso não existir no Coolify, um push na `main` não muda nada no servidor. Depois de criado, o recurso só atualiza quando você clica em **Redeploy** (ou se configurar um webhook).

## O que vai subir

```
claude.ai / Claude Code
  → https://<dominio>/mcp           Traefik do Coolify (HTTPS)
  → serviço auth  (:8080)           mcp-auth-proxy 2.11.1: OAuth 2.1 com senha
  → http://whatsapp:8765/mcp        rede interna do compose; o proxy põe o Bearer
  → serviço whatsapp                este fork; volume com a sessão e o cache
```

Só o `auth` recebe domínio. O `whatsapp` não publica porta nenhuma, e quem chega nele sem o token recebe 401.

## 1. Gerar os segredos

No seu computador (Git Bash, WSL ou Linux):

```bash
openssl rand -hex 32
```

```bash
openssl rand -base64 24
```

O primeiro é o `WHATSAPP_MCP_TOKEN`; o segundo, a `AUTH_PASSWORD` (a senha que você digita na tela de login do conector). Guarde os dois no gerenciador de senhas. Eles não vão para o Git.

## 2. Criar o recurso

1. No Coolify: **Projects** → seu projeto → ambiente (ex.: `production`) → **+ New** → **Public Repository**.
2. Repository URL: `https://github.com/Guimaraes-Davi/mcp-whatsapp` → **Check repository**.
3. Branch: `main`.
4. Build Pack: **Docker Compose**. Base Directory `/`, Docker Compose Location `/docker-compose.yml`.
5. **Continue**. O Coolify lê o compose e mostra os dois serviços, `whatsapp` e `auth`.

## 3. Domínio só no `auth`

Na configuração do recurso, em **Services**:

- `auth` → **Domains**: `https://zap.exemplo.com:8080` (troque pelo seu domínio e pelo subdomínio que quiser). O `:8080` diz ao Traefik a porta do container; o endereço público continua sendo `https://zap.exemplo.com`, sem porta.
- `whatsapp` → deixe **sem domínio**.

Com o DNS curinga do seu domínio (`*.seu-dominio`) já apontando para o VPS, não precisa criar registro novo. O certificado sai sozinho pelo Traefik.

## 4. Variáveis de ambiente

Na aba **Environment Variables** o Coolify já lista as variáveis do compose. Preencha:

| Variável | Obrigatória | Padrão | Exemplo | Como gerar ou o que pôr |
|---|---|---|---|---|
| `ZAP_DOMAIN` | sim | — | `zap.exemplo.com` | O mesmo domínio do passo 3, **sem** `https://` e **sem** `:8080` |
| `WHATSAPP_MCP_TOKEN` | sim | — | `9f2c…` (64 caracteres) | `openssl rand -hex 32` |
| `AUTH_PASSWORD` | sim | — | `kQ3…` | `openssl rand -base64 24`; marque como secreta |
| `WHATSAPP_PAIR_PHONE` | recomendada | vazio | `5585999998888` | Seu número com 55 e DDD, só dígitos. Vazio = QR no log |
| `WHATSAPP_MCP_READ_ONLY` | não | `1` | `1` | `1` só leitura; `0` libera envio (seção 9) |
| `WHATSAPP_MCP_MAX_MEDIA_MB` | não | `10` | `10` | Tamanho máximo do arquivo que o `download_media` devolve (até 50) |
| `WHATSAPP_MCP_MAX_UPLOAD_KB` | não | `512` | `512` | Tamanho máximo do arquivo enviado em base64 (até 700) |
| `WHATSAPP_MCP_BLOCKED_CHATS` | não | vazio | `5585988887777,120363…@g.us` | Chats que o Claude nunca vê nem recebe envio |
| `WHATSAPP_MCP_MAX_SENDS_PER_HOUR` | não | `30` | `30` | Envios por hora, somando todas as tools de envio |
| `WHATSAPP_MCP_MAX_CHATS_PER_HOUR` | não | `15` | `15` | Conversas diferentes que podem receber envio por hora |
| `WHATSAPP_MCP_DISABLED_TOOLS` | não | vazio | `leave_group,block_contact` | Tools que não devem existir; nome errado impede o serviço de subir |

Dicas:

- Use a senha em texto em `AUTH_PASSWORD`. Não troque por `PASSWORD_HASH`: o hash bcrypt tem `$` e o compose tentaria interpretar.
- Em `WHATSAPP_MCP_BLOCKED_CHATS`, número de celular brasileiro funciona com ou sem o 9 da frente. Para pegar o JID de um grupo, peça ao Claude um `list_chats` e copie o `jid`.

## 5. Primeiro deploy e o código de pareamento

1. Clique em **Deploy**. O primeiro build compila o Go dentro da imagem e leva alguns minutos.
2. Quando os dois serviços estiverem verdes, abra **Logs** do serviço `whatsapp` e procure por `>>>`:

   ```
   >>> CODIGO DE PAREAMENTO: ABCD-EFGH (valido por cerca de 2 min)
   >>>   no celular de 55*******8888: WhatsApp > Dispositivos conectados > Conectar dispositivo > Conectar com numero de telefone
   ```

   Sem `WHATSAPP_PAIR_PHONE`, aparece `>>> QR DE PAREAMENTO` seguido do QR desenhado em texto. Dá para escanear direto da tela do log; se ele sair deformado, prefira o código por telefone.

O serviço fica *healthy* mesmo sem pareamento, de propósito: assim o Coolify não reinicia o container no meio do pareamento.

## 6. Parear no celular

1. No celular: WhatsApp → **Configurações** (ou ⋮) → **Dispositivos conectados** → **Conectar dispositivo**.
2. Toque em **Conectar com número de telefone** e digite o código do log.
3. No log aparece `>>> PAREADO COMO 55*******8888`.

O código vale cerca de 2 minutos. Se expirar, outro aparece no log em poucos segundos, até 10 vezes seguidas. Depois disso, um novo a cada 15 minutos. Para ganhar um código na hora, reinicie só o serviço `whatsapp` (**Restart**).

Logo depois de parear, o WhatsApp manda o histórico recente aos poucos. Deixe o celular online por alguns minutos antes de estranhar uma lista de conversas vazia.

## 7. Testar o OAuth

No navegador ou no terminal:

```bash
curl https://zap.exemplo.com/.well-known/oauth-protected-resource
```

Tem que voltar um JSON com `"resource":"https://zap.exemplo.com/"`. E, sem login, o `/mcp` recusa:

```bash
curl -i -X POST https://zap.exemplo.com/mcp
```

A resposta esperada é `401` com `{"error":"Unauthorized"}`.

## 8. Ligar o conector

### claude.ai (web, desktop e celular)

1. No claude.ai pelo navegador: **Settings** → **Connectors** → **Add custom connector**.
2. Nome: `WhatsApp`. URL: `https://zap.exemplo.com/mcp`.
3. **Connect** abre a tela de login do MCP Auth Proxy. Digite a `AUTH_PASSWORD` e depois clique em **Authorize**.
4. O conector vale também no app desktop e no celular, porque fica na sua conta.

Primeiro teste numa conversa: "use o get_status do WhatsApp" e depois "liste minhas conversas recentes".

O claude.ai pede aprovação antes das tools marcadas como destrutivas (apagar, editar, sair de grupo, bloquear, mudar privacidade).

### Claude Code

```bash
claude mcp add --transport http --scope user zap https://zap.exemplo.com/mcp
```

Depois, dentro do Claude Code, rode `/mcp`, escolha `zap` e **Authenticate**: abre o navegador na mesma tela de senha.

## 9. Sair do read-only

Com tudo estável:

1. Troque `WHATSAPP_MCP_READ_ONLY` para `0`.
2. **Redeploy** (ou **Restart**).

Os limites continuam valendo: 30 envios por hora, 15 conversas diferentes por hora e, do upstream, **45 segundos entre dois envios quaisquer** (90 s para quem nunca te mandou mensagem). Ao estourar, a tool responde `rate limited: … retry in 12m, at 15:04 UTC`.

Com o envio ligado, o `send_file` também aceita o arquivo em base64 (até `WHATSAPP_MCP_MAX_UPLOAD_KB`), porque o claude.ai não enxerga o disco do servidor. Na prática o base64 só serve para arquivo pequeno: o modelo precisa escrever o arquivo inteiro como texto no argumento.

Para arquivo de qualquer tamanho (um PDF, por exemplo), use a tool `forward_media`, que liga junto com o `WHATSAPP_MCP_MAX_UPLOAD_KB`: mande o arquivo para o seu próprio número pelo celular e peça ao Claude para encaminhar. O servidor baixa o arquivo do WhatsApp e envia de novo, sem o arquivo passar pelo Claude.

## 10. Quando o vínculo cair

Se o celular desconectar o aparelho (manualmente ou porque ficou muito tempo sem internet; o WhatsApp costuma derrubar aparelhos conectados depois de uns 14 dias com o celular offline), o log mostra:

```
>>> VINCULO DESFEITO (o celular desconectou este aparelho ou o WhatsApp encerrou a sessao); pareando de novo
>>> CODIGO DE PAREAMENTO: …
```

Não precisa reiniciar nada: pegue o código novo no log e repita a seção 6. Se já passou das 10 tentativas, reinicie o serviço `whatsapp` para ter um código na hora.

Queda de internet sem logout não precisa de nada: a conexão volta sozinha. Se o WhatsApp estiver fora do ar justamente na hora em que o container sobe, o processo encerra e o `restart: unless-stopped` o sobe de novo; isso aparece no log como `boot driver: failed to dial`.

## 11. Segunda instância para outra pessoa

Cada pessoa tem o seu recurso, separado do seu:

1. Repita a seção 2 com o mesmo repositório, em outro recurso.
2. Outro domínio no `auth` (ex.: `https://zap-maria.exemplo.com:8080`) e o `ZAP_DOMAIN` correspondente.
3. **Outro** `WHATSAPP_MCP_TOKEN`, **outra** `AUTH_PASSWORD` e o número dela em `WHATSAPP_PAIR_PHONE`.
4. Confira em **Storages** que os volumes do recurso novo têm nomes diferentes dos seus. Dois serviços nunca podem usar o mesmo volume de sessão.
5. A pessoa pareia pelo log do recurso dela e adiciona o conector com o domínio dela.

## Problemas comuns

| Sintoma | Causa provável |
|---|---|
| `/mcp` pelo conector dá 404 | O destino do `auth` ganhou `/mcp` no fim. Tem que ser `http://whatsapp:8765`, sem caminho (o proxy repete o caminho pedido) |
| `host not allowed` (403) no log do proxy | `WHATSAPP_MCP_ALLOWED_HOSTS` não chegou ao `whatsapp`; confira o compose |
| `serve: WHATSAPP_PAIR_PHONE: …` e o container para | Número com espaço, traço ou parênteses. Só dígitos, começando por 55 |
| O claude.ai não mostra o arquivo baixado | Arquivo grande demais para o cliente. Teste com `WHATSAPP_MCP_MAX_MEDIA_MB=5`; acima do limite a tool só informa o tamanho |
| O conector pede login de novo depois de um redeploy | O volume `auth-data` foi apagado; ele guarda as chaves do OAuth |
| Conversas sumidas | Estão em `WHATSAPP_MCP_BLOCKED_CHATS` |

## Backup

Os volumes `whatsapp-store` (sessão, cache de mensagens e mídia baixada) e `auth-data` (chaves do OAuth) são tudo o que importa. Quem tem uma cópia do `whatsapp-store` tem acesso ao seu WhatsApp: trate o backup como senha.
