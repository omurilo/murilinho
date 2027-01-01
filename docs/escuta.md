# Murilinho Escuta · prévia para Mac

App para Apple Silicon e macOS 15 ou posterior. Funciona com o controlador desligado. A transcrição roda no Mac com [TinyASR](https://github.com/dkaraush/tinyasr). A distribuição oficial do controlador inclui o app e os modelos. A primeira instalação e a inicialização após a atualização instalam o app em `~/Applications`. Se já existir em `/Applications` ou `~/Applications`, a cópia atual é mantida. Para tentar de novo, rode `./murilinho escuta install` na pasta do controlador. O comando funciona sem rede e não abre a captura.

Abra o app uma vez para registrar os atalhos do painel. Ele tem assinatura ad hoc e não é notarizado. A captura de áudio e o microfone continuam dependendo das permissões do macOS. A integração direta com o Drive ainda requer rclone e autorização da conta.

## Compilar separadamente para desenvolvimento

Com Xcode ou Command Line Tools recentes, Rust e Cargo instalados, rode na raiz dos fontes. Use uma pasta separada para as dependências. Revise a versão e as licenças do TinyASR e dos modelos antes de distribuir qualquer build.

```sh
asr="$(mktemp -d)/tinyasr"
git clone --depth 1 --filter=blob:none --sparse https://github.com/dkaraush/tinyasr.git "$asr"
git -C "$asr" sparse-checkout set --no-cone '/Cargo.toml' '/LICENSE' '/include/' '/src/' '/models/en-es-it-pt.tzf.gz' '/models/silero_vad.onnx.gz'
TINYASR_DIR="$asr" ./escuta/build.sh test
open "escuta/.build/Murilinho Escuta.app"
```

O teste usa a voz Luciana do macOS, sem microfone ou reunião. Omita `test` para só compilar. Por padrão a assinatura é ad hoc. Para uma identidade estável use `ESCUTA_SIGN_ID`. Ao recompilar, o macOS pode pedir acesso novamente. Abra o app uma vez para registrar o atalho do painel.

## Durante a chamada

1. Abra o huddle no Slack e confira o aplicativo selecionado. Para Teams ou Zoom, escolha o app correspondente. Para Meet, use um navegador dedicado. A captura por aplicativo pode incluir outras abas, notificações e chamadas do mesmo app. Silencie o que não deve entrar. Use fones.
2. Combine a gravação com todos. Confira idioma, termos e microfone. O microfone é opcional e independente do mudo da chamada. Confirme o consentimento e inicie. Autorize a captura de áudio do sistema e, se escolhido, o microfone no macOS.
3. Confira a prévia. Use o indicador na barra de menus para pausar ou encerrar. **Encerre ao sair da chamada**. O app não detecta o fim do huddle. Há parada ao fechar o aplicativo de origem ou após duas horas, incluindo pausas.
4. Ouça os trechos, confira nomes, números e decisões e salve a revisão. O original é mantido. As trilhas distinguem microfone e reunião, sem identificar os demais participantes. Vozes sobrepostas e ruído podem gerar erros.
5. Para usar como contexto, prepare um pedido no app ou exporte a revisão assinada. Anexe o TXT na DM do bot e escreva a instrução na mensagem. Só envie se o conteúdo puder ser processado pelo Slack e pelo motor escolhido.

## Privacidade e espaço

A biblioteca local fica em `~/Library/Application Support/Murilinho Escuta`. O áudio em blocos, texto e revisão usam AES-GCM com chave nas Chaves deste Mac. Sem a chave, inclusive em outro Mac, a cópia do Drive não basta para recuperar o conteúdo. Tamanhos e datas podem ser visíveis. O painel local lê apenas um indicador de estado temporário. Nenhuma gravação inicia pelo navegador.

Para guardar novas sessões no Drive, conecte sua conta no Google Drive para computador e selecione uma **pasta privada** em Meu Drive pelo app. Confira os [acessos herdados](https://developers.google.com/workspace/drive/api/guides/manage-sharing). A escolha vale para esta instalação e não move sessões antigas. A sincronização fica a cargo do Drive. Prefira [streaming](https://support.google.com/drive/answer/13470231?hl=pt-BR) para economizar espaço. Ainda há cache e é preciso espaço durante a gravação. Confira a sincronização antes de liberar espaço. Não apague a pasta sincronizada para limpar o cache.

Para compartilhar, exporte somente o texto revisado e escolha os destinatários no Drive ou na folha de compartilhamento. **TXT e pedidos exportados ficam legíveis**. Mantenha as cópias privadas até revisar. O app não altera permissões do Drive.

## Google Drive direto

Instale o [rclone](https://rclone.org/drive/) em `/opt/homebrew/bin` ou `/usr/local/bin`. Na área Escuta do painel local, use **Configurar Google Drive** ou abra **Google Drive direto** na biblioteca do app. Escolha **Conectar Google Drive** e autorize a conta desejada no navegador. A conta pode ser trocada pelo mesmo menu.

O app usa o escopo `drive.file` do rclone, que pode incluir arquivos criados por outras instalações do rclone com o mesmo cliente OAuth. A autorização do rclone fica em `drive.conf` na pasta local do app, com acesso restrito ao usuário. Proteja esse arquivo. Para revogar, remova o acesso do rclone na conta Google, considerando outras instalações que dependam dele.

Abra uma sessão e confirme **Guardar sessão aberta no Drive**. Cada envio gera uma nova cópia cifrada `.mespack` na raiz de Meu Drive. O app não cria links nem concede acesso. Use **Listar cópias** para restaurar na biblioteca selecionada. A restauração exige a chave local, valida cada parte e recusa sobrescrever a mesma sessão. Escolha outra pasta para testar a recuperação. Horários da lista são os dos envios.

A cópia direta requer espaço temporário para um pacote e mantém o original local. Para gravar sem manter outra biblioteca no Mac, escolha uma pasta em streaming. Os dois modos são independentes.

## Selo e verificação

- **Exportar TXT assinado**, **Compartilhar** e **Preparar pedido com contexto** usam a versão salva. A assinatura Ed25519 cobre todos os bytes depois da primeira quebra de linha, incluindo o tipo de texto, o estado da sessão, o pedido opcional e os SHA-256 do texto e do pacote cifrado. A chave privada de assinatura e a de criptografia são independentes e ficam nas Chaves do Mac.
- Use **Chave pública** e entregue o arquivo por um canal de confiança separado. Quem recebe seleciona o TXT e a chave na área **Murilinho Escuta** do painel. Uma chave entregue junto com um arquivo por um desconhecido não prova identidade.
- O navegador verifica a assinatura localmente com Web Crypto em contexto seguro. Com um pacote da mesma versão, compara também o SHA-256 dos bytes cifrados. O TXT tem limite de 8 MiB e o pacote opcional de 512 MiB. Use o original, sem copiar e colar ou mudar quebras de linha. Uma nova revisão requer nova exportação e nova cópia.
- O selo vincula a declaração do titular da chave ao pacote e detecta adulteração posterior. Não comprova que a fala ocorreu, que a transcrição está correta ou que a revisão é fiel.
