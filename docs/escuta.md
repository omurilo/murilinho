# Murilinho Escuta

Transcreve chamadas no próprio computador, deixa você revisar e prepara um pedido com esse contexto para o bot. Nenhum áudio sai da máquina para ser transcrito. **Só grave com o consentimento de todos.**

| | Mac | Linux |
| --- | --- | --- |
| Requisitos | Apple Silicon e macOS 15 ou mais novo | x64 ou ARM, com PulseAudio ou PipeWire. O app pede o WebKitGTK 4.1, do Ubuntu 22.04 em diante |
| Como se usa | App com janela e barra de menus | App com janela, ou comandos no terminal |
| Instalação | Vem com o controlador | O instalador pergunta. Depois, `./murilinho escuta install` |
| Captura | Só o aplicativo escolhido, com microfone opcional | Só o aplicativo escolhido, com microfone opcional |
| Cópia direta no Google Drive | Sim, com rclone | Sim, com rclone |
| Texto assinado, conferido no painel | Sim | Sim |

Em Mac Intel e em Windows ele não está disponível. Uma sessão só abre no computador em que foi gravada, porque a chave não sai dele.

- [Linux](#linux) · [Mac](#mac) · [Selo e verificação](#selo-e-verificação)

## Linux

Precisa de `pactl`, `parec` e `paplay`, que vêm no pacote `pulseaudio-utils` das distribuições. Eles também falam com o PipeWire.

O instalador do Murilinho pergunta se você quer transcrever chamadas e já baixa o que falta, perto de 35 MB. Para instalar depois:

```sh
cd ~/.murilinho
./murilinho escuta install
```

Quando uma versão nova do controlador precisa de outro transcritor, ele o atualiza sozinho ao iniciar. Isso só vale para quem já instalou.

### No app

Abra **Murilinho Escuta** no menu de aplicativos ou rode `./murilinho escuta open`. Se faltar a biblioteca que desenha a janela, a instalação diz qual pacote instalar: `libwebkit2gtk-4.1-0` no Ubuntu e no Debian, `webkit2gtk4.1` no Fedora.

![App do Escuta gravando uma chamada](img/escuta-gravando.png)

1. **Entre na chamada antes.** A lista mostra só os aplicativos que estão com som. Em navegador, o som de outras abas entra junto, então prefira uma janela só para a chamada.
2. **Confirme que todos sabem e concordam.** O microfone é opcional, vai em uma trilha separada e não segue o mudo da chamada. Informar nomes e siglas ajuda a transcrição.
3. **Acompanhe, pause e encerre.** A gravação também termina quando o aplicativo fecha, depois de dois minutos sem nenhum som dele ou ao chegar a duas horas. Com a janela minimizada ela continua. Ao fechar, o app pergunta se é para encerrar, e o que já foi ouvido fica salvo.
4. **Confira.** Cada frase tem um botão para ouvir. Em **Corrigir o texto** você salva uma revisão, e o original continua guardado.
5. **Use no bot.** **Salvar o pedido** gera um arquivo assinado. Anexe na DM do bot. Nada é enviado sozinho.

![Conferência de uma sessão gravada](img/escuta-revisao.png)

### No terminal

```sh
./murilinho escuta record        # já dentro da chamada
./murilinho escuta show 1        # frases numeradas
./murilinho escuta play 1 7      # ouvir a sétima
./murilinho escuta review 1      # corrigir no seu editor
./murilinho escuta export 1 --request "crie os cards do que foi decidido"
```

Enter pausa e continua. `fim` ou Ctrl+C encerra. `--mic` inclui o microfone, `--terms "Ana Prado, checkout"` ajuda com nomes e `--lang en`, `es` ou `it` troca o idioma. `escuta help` mostra todos os comandos.

### Cópias e Google Drive

A cópia cifrada (`.mespack`) guarda a sessão inteira: áudio, texto e revisão. No app, use **Salvar cópia cifrada** e, para trazer de volta, **Cópias e Google Drive**. No terminal, `escuta export 1 --pack sessao.mespack` e `escuta restore sessao.mespack`.

Para usar o Drive, instale o [rclone](https://rclone.org/drive/) e conecte sua conta pelo app ou com `escuta drive connect`. A autorização acontece no navegador. Depois, `escuta drive save 1` envia, `escuta drive list` mostra as cópias e `escuta drive restore 1` traz de volta a primeira da lista.

- O acesso pedido é o `drive.file`, que só enxerga arquivos criados pelo próprio rclone. A autorização fica em `drive.conf`, na pasta do Escuta, legível só por você. O seu rclone de uso geral não é usado nem alterado.
- A restauração confere cada parte com a chave e nunca substitui uma sessão que já existe.
- **A cópia só abre no computador que gravou.** A chave não vai junto. Ela serve para liberar espaço ou desfazer uma exclusão, não para trocar de máquina.

### Segurança

**Onde fica.** As sessões ficam em `~/.local/share/murilinho-escuta`, com áudio, texto e revisão cifrados (AES-GCM). As chaves vão para o chaveiro da sessão, se o programa `secret-tool` estiver instalado (pacote `libsecret-tools`) e houver um chaveiro ativo. Sem ele, ficam em arquivos com permissão só sua: protegem uma cópia da pasta de sessões, mas não de quem já usa a sua conta.

**Quem pode gravar.** O app conversa com o controlador por um endereço local que só ele consegue abrir, com um código que vale uma vez e vence em um minuto. Ele é separado do painel, que mostra o estado mas não inicia nada, porque qualquer programa do computador alcança o painel. No terminal, o consentimento é digitado. Se o agente tentar gravar ou abrir o app por comando, o bot sempre pede a sua aprovação. Isso não protege de um programa malicioso que já rode com a sua conta.

**Limites.** Um aplicativo que abre o som em blocos grandes, como um tocador de música, pode perder o primeiro instante. Ruído e vozes sobrepostas geram erros. Testado no Ubuntu 24.04 com PulseAudio e som virtual. Ainda não testamos com PipeWire, com cada aplicativo de chamada nem o envio para uma conta real do Drive a partir do Linux.

### Compilar o transcritor e o app

Com Rust, `musl-tools`, `zip`, `file`, `libgtk-3-dev` e `libwebkit2gtk-4.1-dev` instalados, rode em um Linux:

```sh
rustup target add x86_64-unknown-linux-musl
./escuta/linux/build.sh escuta.zip
```

O script baixa o [TinyASR](https://github.com/dkaraush/tinyasr) em uma revisão fixa e gera um programa estático, sem rede e sem acesso a arquivos além dos modelos. O áudio entra pela entrada padrão e o texto sai pela saída padrão. A janela (`janela.c`) é um programa pequeno em GTK que só mostra a página do Escuta.

## Mac

App para Apple Silicon e macOS 15 ou posterior. Funciona com o controlador desligado. A transcrição roda no Mac com [TinyASR](https://github.com/dkaraush/tinyasr). A distribuição oficial do controlador inclui o app e os modelos. A primeira instalação e a inicialização após a atualização instalam o app em `~/Applications`. Se já existir em `/Applications` ou `~/Applications`, a cópia atual é mantida. Para tentar de novo, rode `./murilinho escuta install` na pasta do controlador. O comando funciona sem rede e não abre a captura.

Abra o app uma vez para registrar os atalhos do painel. Ele tem assinatura ad hoc e não é notarizado. A captura de áudio e o microfone continuam dependendo das permissões do macOS. A integração direta com o Drive ainda requer rclone e autorização da conta.

### Compilar separadamente para desenvolvimento

Com Xcode ou Command Line Tools recentes, Rust e Cargo instalados, rode na raiz dos fontes. Use uma pasta separada para as dependências. Revise a versão e as licenças do TinyASR e dos modelos antes de distribuir qualquer build.

```sh
asr="$(mktemp -d)/tinyasr"
git clone --depth 1 --filter=blob:none --sparse https://github.com/dkaraush/tinyasr.git "$asr"
git -C "$asr" sparse-checkout set --no-cone '/Cargo.toml' '/LICENSE' '/include/' '/src/' '/models/en-es-it-pt.tzf.gz' '/models/silero_vad.onnx.gz'
TINYASR_DIR="$asr" ./escuta/mac/build.sh test
open "escuta/mac/.build/Murilinho Escuta.app"
```

O teste usa a voz Luciana do macOS, sem microfone ou reunião. Omita `test` para só compilar. Por padrão a assinatura é ad hoc. Para uma identidade estável use `ESCUTA_SIGN_ID`. Ao recompilar, o macOS pode pedir acesso novamente. Abra o app uma vez para registrar o atalho do painel.

### Durante a chamada

1. Abra o huddle no Slack e confira o aplicativo selecionado. Para Teams ou Zoom, escolha o app correspondente. Para Meet, use um navegador dedicado. A captura por aplicativo pode incluir outras abas, notificações e chamadas do mesmo app. Silencie o que não deve entrar. Use fones.
2. Combine a gravação com todos. Confira idioma, termos e microfone. O microfone é opcional e independente do mudo da chamada. Confirme o consentimento e inicie. Autorize a captura de áudio do sistema e, se escolhido, o microfone no macOS.
3. Confira a prévia. Use o indicador na barra de menus para pausar ou encerrar. **Encerre ao sair da chamada**. O app não detecta o fim do huddle. Há parada ao fechar o aplicativo de origem ou após duas horas, incluindo pausas.
4. Ouça os trechos, confira nomes, números e decisões e salve a revisão. O original é mantido. As trilhas distinguem microfone e reunião, sem identificar os demais participantes. Vozes sobrepostas e ruído podem gerar erros.
5. Para usar como contexto, prepare um pedido no app ou exporte a revisão assinada. Anexe o TXT na DM do bot e escreva a instrução na mensagem. Só envie se o conteúdo puder ser processado pelo Slack e pelo motor escolhido.

### Privacidade e espaço

A biblioteca local fica em `~/Library/Application Support/Murilinho Escuta`. O áudio em blocos, texto e revisão usam AES-GCM com chave nas Chaves deste Mac. Sem a chave, inclusive em outro Mac, a cópia do Drive não basta para recuperar o conteúdo. Tamanhos e datas podem ser visíveis. O painel local lê apenas um indicador de estado temporário. Nenhuma gravação inicia pelo navegador.

Para guardar novas sessões no Drive, conecte sua conta no Google Drive para computador e selecione uma **pasta privada** em Meu Drive pelo app. Confira os [acessos herdados](https://developers.google.com/workspace/drive/api/guides/manage-sharing). A escolha vale para esta instalação e não move sessões antigas. A sincronização fica a cargo do Drive. Prefira [streaming](https://support.google.com/drive/answer/13470231?hl=pt-BR) para economizar espaço. Ainda há cache e é preciso espaço durante a gravação. Confira a sincronização antes de liberar espaço. Não apague a pasta sincronizada para limpar o cache.

Para compartilhar, exporte somente o texto revisado e escolha os destinatários no Drive ou na folha de compartilhamento. **TXT e pedidos exportados ficam legíveis**. Mantenha as cópias privadas até revisar. O app não altera permissões do Drive.

### Google Drive direto

Instale o [rclone](https://rclone.org/drive/) em `/opt/homebrew/bin` ou `/usr/local/bin`. Na área Escuta do painel local, use **Configurar Google Drive** ou abra **Google Drive direto** na biblioteca do app. Escolha **Conectar Google Drive** e autorize a conta desejada no navegador. A conta pode ser trocada pelo mesmo menu.

O app usa o escopo `drive.file` do rclone, que pode incluir arquivos criados por outras instalações do rclone com o mesmo cliente OAuth. A autorização do rclone fica em `drive.conf` na pasta local do app, com acesso restrito ao usuário. Proteja esse arquivo. Para revogar, remova o acesso do rclone na conta Google, considerando outras instalações que dependam dele.

Abra uma sessão e confirme **Guardar sessão aberta no Drive**. Cada envio gera uma nova cópia cifrada `.mespack` na raiz de Meu Drive. O app não cria links nem concede acesso. Use **Listar cópias** para restaurar na biblioteca selecionada. A restauração exige a chave local, valida cada parte e recusa sobrescrever a mesma sessão. Escolha outra pasta para testar a recuperação. Horários da lista são os dos envios.

A cópia direta requer espaço temporário para um pacote e mantém o original local. Para gravar sem manter outra biblioteca no Mac, escolha uma pasta em streaming. Os dois modos são independentes.

## Selo e verificação

- **Exportar TXT assinado**, **Compartilhar** e **Preparar pedido com contexto** usam a versão salva. A assinatura Ed25519 cobre todos os bytes depois da primeira quebra de linha, incluindo o tipo de texto, o estado da sessão, o pedido opcional e os SHA-256 do texto e do pacote cifrado. A chave privada de assinatura e a de criptografia são independentes e ficam nas Chaves do Mac.
- Use **Chave pública** e entregue o arquivo por um canal de confiança separado. Quem recebe seleciona o TXT e a chave na área **Murilinho Escuta** do painel. Uma chave entregue junto com um arquivo por um desconhecido não prova identidade.
- O navegador verifica a assinatura localmente com Web Crypto em contexto seguro. Com um pacote da mesma versão, compara também o SHA-256 dos bytes cifrados. O TXT tem limite de 8 MiB e o pacote opcional de 512 MiB. Use o original, sem copiar e colar ou mudar quebras de linha. Uma nova revisão requer nova exportação e nova cópia.
- O selo vincula a declaração do titular da chave ao pacote e detecta adulteração posterior. Não comprova que a fala ocorreu, que a transcrição está correta ou que a revisão é fiel.
