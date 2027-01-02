# Roadmap do Murilinho

**O celular é o ponto de partida.** A pessoa deve conseguir pedir pelo Slack, sair de perto do computador e voltar à conversa para decidir ou conferir o resultado. O computador executa o trabalho. O painel web complementa o Slack quando há algo maior para inspecionar.

Este documento descreve propostas em ordem de prioridade. As etapas não têm versão ou data reservada. Para saber o que já funciona, consulte o [guia de uso](uso.md).

## Primeiro · Conseguir sair de perto do computador

### 1. Guardião e recuperação remota

> “Meu pedido parou ou ainda está rodando?”

- Com o controlador acessível, mostrar na DM o último avanço confirmado, o motivo da espera e a próxima ação possível. Distinguir fila, cota, conexão, aprovação e trabalho de uma versão anterior.
- Se o controlador cair, a DM e o painel podem cair juntos. Aproveitar o supervisor e oferecer um caminho de recuperação independente, autenticado e opcional, acessível pelo celular. Manter um único consumidor dos eventos do Slack.
- Distinguir parada intencional de falha. Oferecer diagnóstico, retomada, reinício ou reversão conforme o caso, com autorização e registro. Nunca repetir uma ação de efeito incerto.
- Se a máquina estiver desligada ou sem rede, só um observador externo previamente configurado pode detectar a perda do sinal. Indicar o horário do último contato e o que continua desconhecido.

**Teste de aceite:** interromper o controlador durante um pedido em ambiente de teste. Sem abrir um terminal, identificar a falha pelo celular e recuperar o trabalho sem duplicar o efeito. Repetir com uma parada voluntária e verificar que o Guardião a respeita.

### 2. Decisões e aprovações no celular

> “Já liberei. Voltou a rodar?”

- Reunir em **Precisa de mim** as decisões pendentes, perguntas, acessos vencidos, entregas para conferir e ações prontas para autorização. Mostrar primeiro as que destravam outros trabalhos.
- Atualizar o mesmo cartão na thread. Distinguir autorização recebida, execução retomada e resultado confirmado. Se o alvo ou a ação mudou, explicar o que exige outra decisão.
- Abrir evidências no painel móvel com retorno à mesma conversa. Preservar escopo, prazo e identidade de cada autorização, inclusive ao agrupar itens.

**Teste de aceite:** simular perda de conexão após aprovar. Ao reabrir a thread, a pessoa consegue saber o que ocorreu e qual é o próximo passo sem aprovar às cegas.

## Depois · Retomar pelo assunto e acompanhar até a entrega

### 3. Memória por projeto e continuidade entre motores

> “Cadê a correção de ontem? Continua com o outro motor.”

- Reconhecer repositório, serviço, card e PR em pedidos comuns. Propor o trabalho correspondente, perguntar em caso de ambiguidade e permitir corrigir o vínculo.
- Exibir objetivo, decisões, evidências, pendências e links para as fontes. Reaproveitar a memória de projeto e a passagem de contexto já existentes.
- Permitir importar uma sessão escolhida do Claude Code ou Codex, com prévia e seleção do que guardar. Respeitar os acessos da conversa atual. Não transportar segredos ou autorizações.

**Teste de aceite:** em outra thread e com outro motor, encontrar a tarefa, confirmar o último efeito e continuar sem recontar a história ou expor dados entre conversas.

### 4. Acompanhamento da entrega até o ambiente

> “Acompanha a PR. Depois do merge, confere qual versão chegou em staging.”

- Ampliar o acompanhamento de PR para reagir a mudanças no CI, revisão, merge, publicação e ambiente. Salvar o ponto de retomada e liberar o trabalhador durante a espera.
- Distinguir CI verde, artefato publicado e versão em execução. Conferir a saúde do serviço e mostrar as evidências no mesmo cartão.
- Solicitar as autorizações necessárias para merge, deploy e comunicação externa. Respeitar bloqueios de mudança. Preparar uma mensagem para aprovação quando houver destinatários.

**Teste de aceite:** com o CI verde e a versão antiga ainda ativa, apontar a divergência. Reconhecer um merge feito fora da thread e continuar apenas as verificações permitidas.

## Em seguida · Reduzir intervenções manuais

### 5. Ferramentas locais sob demanda

> “Eu faço o login e tu continua de onde parou.”

Verificar as capacidades da máquina e do motor antes de prometer uma entrega. Oferecer prévias de alterações, relatórios, imagens e vídeos no celular. Se uma etapa exigir presença local, explicar onde e por quê, salvar o progresso e aguardar. Depois da intervenção, verificar o acesso antes de continuar. Recusas de segurança permanecem válidas.

**Teste de aceite:** concluir uma etapa de autenticação sem transportar senha, código ou cookie pelo Slack e sem repetir as etapas concluídas.

### 6. Especialistas e rotinas sugeridas

> “Faz as mesmas verificações da última entrega.”

A partir de trabalhos autorizados, sugerir uma rotina editável com entradas, verificações, evidências e condições de parada. Mostrar o que motivou a sugestão. O dono decide se salva, altera ou descarta. Uma rotina salva não concede permissão para executá-la.

**Teste de aceite:** reutilizar uma rotina em outro serviço, confirmar o novo alvo e pedir apenas as decisões aplicáveis àquela execução.

## Antes de escolher a plataforma

Para qualquer proposta ligada a um sistema ou arquitetura, **pare antes de implementar e desenhe o caminho multiplataforma**.

1. Descreva como iniciar, decidir, recuperar e conferir pelo celular. Valide também em uma máquina sem sessão gráfica.
2. Mantenha regras, estado e contratos no núcleo compartilhado. Isole diferenças de sistema, como áudio, notificações, armazenamento seguro e supervisão, em adaptadores por capacidade.
3. Planeje macOS e Linux em ARM64 e x86-64. Registre o que falta para Windows nativo, ainda em avaliação. Separe o que foi testado do que se espera que funcione.
4. Se faltar uma capacidade, ofereça uma alternativa segura e documente a limitação. A ausência de interface gráfica não deve derrubar o controlador.
5. Para uma janela local realmente necessária, avaliar **Wails** primeiro, considerando integração com Go, distribuição, acessibilidade e dependências em cada sistema. O uso remoto deve continuar independente dessa janela.

## Como saber se melhorou

Medir, por duas semanas, a proporção de trabalhos concluídos pelo celular sem precisar abrir outro agente. Perguntar de forma opcional ao encerrar e publicar a cobertura das respostas junto com a proporção. Separar escolha pessoal, login presencial, ferramenta ausente e falha de continuidade. Não inspecionar outros históricos por padrão.

Acompanhar também aprovações sem progresso confirmado, efeitos duplicados e entregas com evidência. Menos cliques só conta como melhoria se as ações continuarem autorizadas e verificáveis.
