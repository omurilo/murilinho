# Murilinho Escuta · prévia para Mac

App opcional para Apple Silicon e macOS 15 ou posterior. Funciona com o controlador desligado. A transcrição roda no Mac com [TinyASR](https://github.com/dkaraush/tinyasr). O instalador do bot não inclui o app nem os modelos.

## Compilar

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
5. Para usar como contexto, prepare um pedido no app ou exporte a revisão e abra o TXT na área Escuta do painel local. Anexe o TXT na DM do bot e escreva a instrução na mensagem. Só envie se o conteúdo puder ser processado pelo Slack e pelo motor escolhido.

## Privacidade e espaço

A biblioteca local fica em `~/Library/Application Support/Murilinho Escuta`. O áudio em blocos, texto e revisão usam AES-GCM com chave nas Chaves deste Mac. Sem a chave, inclusive em outro Mac, a cópia do Drive não basta para recuperar o conteúdo. Tamanhos e datas podem ser visíveis. O painel local lê apenas um indicador de estado temporário. Nenhuma gravação inicia pelo navegador.

Para guardar novas sessões no Drive, conecte sua conta no Google Drive para computador e selecione uma **pasta privada** em Meu Drive pelo app. Confira os [acessos herdados](https://developers.google.com/workspace/drive/api/guides/manage-sharing). A escolha vale para esta instalação e não move sessões antigas. A sincronização fica a cargo do Drive. Prefira [streaming](https://support.google.com/drive/answer/13470231?hl=pt-BR) para economizar espaço. Ainda há cache e é preciso espaço durante a gravação. Confira a sincronização antes de liberar espaço. Não apague a pasta sincronizada para limpar o cache.

Para compartilhar, exporte somente o texto revisado e escolha os destinatários no Drive ou na folha de compartilhamento. **TXT e pedidos exportados ficam legíveis**. Mantenha as cópias privadas até revisar. O app não altera permissões do Drive.
