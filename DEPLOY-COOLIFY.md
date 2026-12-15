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

sandbox do claude.ai (curl)          só se você ligar o upload por link (seção 10)
  → https://<dominio-upload>/u/…    Traefik do Coolify (HTTPS)
  → whatsapp:8768                   só aceita PUT /u/<token>; o resto é 404
```

O domínio do MCP fica só no `auth`. O `whatsapp` só ganha domínio para a porta 8768, a do upload por link; a 8765 (MCP) nunca fica exposta, e quem chega nela sem o token recebe 401.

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
- `whatsapp` → deixe **sem domínio** por enquanto. Ele só ganha um domínio, na porta 8768, quando você ligar o upload por link (seção 10).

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
| `UPLOAD_DOMAIN` | não | vazio | `zap-arquivos.exemplo.com` | Liga o upload por link (seção 10). Sem `https://` e sem porta. Vazio = desligado |
| `WHATSAPP_MCP_UPLOAD_MAX_MB` | não | `100` | `100` | Tamanho máximo de um arquivo enviado por link (até 2048) |
| `WHATSAPP_MCP_UPLOAD_QUOTA_MB` | não | `1024` | `1024` | Espaço total dos arquivos enviados por link |
| `WHATSAPP_MCP_UPLOAD_TTL_HOURS` | não | `24` | `24` | Horas até a faxina apagar um arquivo enviado por link (até 720) |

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

Para arquivo que está no sandbox do Claude (PDF assinado, planilha, vídeo), o caminho certo é o upload por link da seção 10.

Para arquivo que já está numa conversa, use a tool `forward_media`, que liga junto com o `WHATSAPP_MCP_MAX_UPLOAD_KB`: mande o arquivo para o seu próprio número pelo celular e peça ao Claude para encaminhar. O servidor baixa o arquivo do WhatsApp e envia de novo, sem o arquivo passar pelo Claude.

## 10. Upload por link (arquivos do sandbox do Claude)

Com isto, o Claude do claude.ai sobe o arquivo que gerou (PDF, planilha, vídeo) com `curl` para o servidor, manda com `send_file` quantas vezes precisar e apaga depois. Precisa do envio liberado (seção 9).

> **Push não é deploy.** Antes de testar, confira em **Deployments** (ou no topo da página do recurso) o commit que está rodando. Se for anterior ao commit desta função, clique em **Redeploy**.

### 10.1 Domínio no serviço `whatsapp`

1. No recurso, em **Services** → `whatsapp` → **Domains**: `https://zap-arquivos.davi-guimaraes.com:8768`. O `:8768` só diz ao Traefik a porta do container; o endereço público fica `https://zap-arquivos.davi-guimaraes.com`, sem porta.
2. **Save**. O DNS curinga do seu domínio já cobre o subdomínio; o certificado sai sozinho.
3. Se o DNS do domínio passa pelo **proxy do Cloudflare** (nuvem laranja), o plano grátis recusa corpo acima de **100 MB**: um arquivo maior volta com erro 413 do Cloudflare antes de chegar ao servidor. Para arquivos maiores, deixe esse registro como **DNS only** (nuvem cinza).

### 10.2 Variável

1. Em **Environment Variables**: `UPLOAD_DOMAIN` = `zap-arquivos.davi-guimaraes.com` (sem `https://`, sem porta).
2. Opcional: `WHATSAPP_MCP_UPLOAD_MAX_MB`, `WHATSAPP_MCP_UPLOAD_QUOTA_MB` e `WHATSAPP_MCP_UPLOAD_TTL_HOURS` (padrões 100, 1024 e 24).
3. **Redeploy**.

### 10.3 Conferir no log

Em **Logs** do serviço `whatsapp`, logo depois do `media root`:

```
upload links: listening on [::]:8768 for PUT https://zap-arquivos.davi-guimaraes.com/u/<token> into /home/app/store/uploads/.uploads
fork settings: …; upload links via https://zap-arquivos.davi-guimaraes.com (100 MB/file, quota 1024 MB, kept 24h, listener 0.0.0.0:8768)
```

Se aparecer `upload links: off in read-only mode`, falta a seção 9. Sem nenhuma das linhas, o `UPLOAD_DOMAIN` não chegou ao serviço.

### 10.4 Testar com curl

No seu computador:

```bash
curl -i -X PUT --data 'x' https://zap-arquivos.davi-guimaraes.com/u/teste
```

Tem que voltar `404` com `404 page not found`. Isso só mostra que o certificado e o domínio respondem: o 404 do servidor é igual ao do Traefik quando o domínio não está ligado a nada. Um `502`, `503` ou `no available server` quer dizer que o Traefik não alcança a porta 8768 (confira o `:8768` no domínio).

O que prova que funciona é o teste completo, numa conversa do claude.ai: "crie um link de upload para teste.txt". Pegue o `upload_url` da resposta e rode no terminal:

```bash
echo 'teste' > teste.txt
curl --fail-with-body -T teste.txt '<upload_url>'
```

A resposta é um JSON com `upload_id`, `size` (6) e `sha256`. Depois peça ao Claude "liste meus uploads" e "apague todos os uploads". Rodar o mesmo `curl` de novo dá `404`: o link vale uma vez só.

### 10.5 Liberar o domínio no sandbox do Claude

O sandbox do claude.ai só alcança domínios liberados. Nas configurações do claude.ai, na parte de execução de código e acesso de rede (**Settings** → **Capabilities**), acrescente `zap-arquivos.davi-guimaraes.com` aos domínios permitidos. O nome exato da opção pode variar; numa conta de organização, quem libera pode ser o administrador. Sem isso, o `curl` do Claude falha com erro de conexão ou de proxy, não com 404.

### 10.6 Arquivo grande cortado no meio

O Traefik do Coolify costuma encerrar uma requisição que leva mais de 60 s lendo o corpo. Um vídeo de 100 MB a partir de uma conexão lenta pode bater nisso: o `curl` falha perto de 1 minuto (`HTTP/2 stream … was not closed cleanly` ou `502`) e o servidor apaga o parcial. Só se acontecer: **Servers** → seu servidor → **Proxy**, acrescente ao `command` do Traefik a linha

```
- '--entrypoints.https.transport.respondingTimeouts.readTimeout=3600s'
```

e clique em **Restart Proxy**. Isso vale para todos os sites do VPS.

## 11. Quando o vínculo cair

Se o celular desconectar o aparelho (manualmente ou porque ficou muito tempo sem internet; o WhatsApp costuma derrubar aparelhos conectados depois de uns 14 dias com o celular offline), o log mostra:

```
>>> VINCULO DESFEITO (o celular desconectou este aparelho ou o WhatsApp encerrou a sessao); pareando de novo
>>> CODIGO DE PAREAMENTO: …
```

Não precisa reiniciar nada: pegue o código novo no log e repita a seção 6. Se já passou das 10 tentativas, reinicie o serviço `whatsapp` para ter um código na hora.

Queda de internet sem logout não precisa de nada: a conexão volta sozinha. Se o WhatsApp estiver fora do ar justamente na hora em que o container sobe, o processo encerra e o `restart: unless-stopped` o sobe de novo; isso aparece no log como `boot driver: failed to dial`.

## 12. Segunda instância para outra pessoa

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
| O claude.ai não mostra `create_upload_link` | Servidor rodando commit antigo (Redeploy), read-only ligado ou `UPLOAD_DOMAIN` vazio; o log da seção 10.3 diz qual |
| `curl` do upload volta `404` com link recém-criado | Link já usado, vencido (15 min) ou de antes de um restart; peça um link novo |
| `curl` do upload volta `413` | Arquivo maior que `WHATSAPP_MCP_UPLOAD_MAX_MB` ou cota cheia (o link continua valendo); peça ao Claude para apagar uploads antigos. Vindo do Cloudflare, é o limite de 100 MB do proxy (seção 10.1) |
| `curl` do upload volta `503` | Já há dois uploads em andamento; tente de novo em instantes (o link continua valendo) |

## Backup

Os volumes `whatsapp-store` (sessão, cache de mensagens, mídia baixada e uploads por link) e `auth-data` (chaves do OAuth) são tudo o que importa. Quem tem uma cópia do `whatsapp-store` tem acesso ao seu WhatsApp: trate o backup como senha.
