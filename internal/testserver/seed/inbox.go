package seed

import "strconv"

// plainMessages are the simple texts of the inbox.
func plainMessages() []message {
	return []message{
		{
			days: 0, mins: 40, from: addr("Mariana Costa", "mariana.costa@acme.com.br"),
			id:      "simple0.seed@lowmail.test",
			subject: "Reunião de planejamento – Q4",
			body:    textQP("Oi Alice,\n\nPodemos marcar a reunião de planejamento do Q4 para quarta às 14h?\nPreciso fechar as metas até sexta.\n\nObrigada,\nMariana\n"),
		},
		{
			days: 0, mins: 130, from: addr("GitHub", "noreply@github.example"),
			id:      "simple1.seed@lowmail.test",
			subject: "[lowmail/core] Pull request #42 merged",
			body:    text8Bit("Merged #42 into main.\n\nfeat(imap): handle unsolicited EXPUNGE during IDLE\n\n-- \nReply to this email directly or view it on GitHub.\n"),
		},
		{
			days: 1, mins: 60, from: addr("Pedro Almeida", "pedro.almeida@acme.com.br"),
			id:      "simple2.seed@lowmail.test",
			subject: "Almoço sexta?",
			flags:   answered,
			body:    textQP("E aí, bora almoçar na sexta? Aquele restaurante novo perto do escritório.\n\nPedro\n"),
		},
		{
			days: 1, mins: 500, from: addr("Linear", "notifications@linear.example"),
			id:      "simple3.seed@lowmail.test",
			subject: "LOW-128: Sync de pastas IMAP",
			body:    text8Bit("Gabriel Lima moved LOW-128 \"Sync de pastas IMAP\" to In Progress.\n\nPriority: High\nCycle: 14\n"),
		},
		{
			days: 2, mins: 300, from: addr("Banco Exemplo", "avisos@bancoexemplo.example"),
			id:      "simple4.seed@lowmail.test",
			subject: "Seu extrato de outubro está disponível",
			flags:   seen,
			body:    textQP("Olá,\n\nSeu extrato mensal já está disponível no internet banking.\nEste é um e-mail automático, não responda.\n"),
		},
		{
			days: 3, mins: 20, from: addr("Lucas Martins", "lucas.martins@acme.com.br"),
			id:      "simple5.seed@lowmail.test",
			subject: "Feedback sobre o protótipo",
			flags:   seen,
			body:    textQP("Alice,\n\nTestei o protótipo ontem. A busca ficou muito rápida!\nSó achei o contraste do modo escuro um pouco baixo.\n\nLucas\n"),
		},
		{
			days: 4, mins: 30, from: addr("Sarah Johnson", "sarah@northwind.example"),
			id:      "simple6.seed@lowmail.test",
			subject: "Partnership proposal follow-up",
			flags:   []string{`\Seen`, `\Answered`, `\Flagged`},
			body:    text8Bit("Hi Alice,\n\nFollowing up on our call last week. Would you be available next Tuesday to go over the partnership proposal in detail?\n\nBest regards,\nSarah Johnson\nNorthwind Traders\n"),
		},
		{
			days: 5, mins: 60, from: addr("Equipe RH", "rh@acme.com.br"),
			id:      "simple7.seed@lowmail.test",
			subject: "Lembrete: avaliação de desempenho",
			flags:   seen,
			body:    textQP("Olá,\n\nLembramos que o prazo para a autoavaliação termina na próxima sexta-feira.\n\nEquipe de RH\n"),
		},
		{
			days: 6, mins: 200, from: addr("AWS Notifications", "no-reply@aws.example"),
			id:      "simple8.seed@lowmail.test",
			subject: "AWS Billing Alert: threshold exceeded",
			flags:   seen,
			body:    text8Bit("Your estimated charges for this month have exceeded USD 50.00.\n\nAccount: 1234-5678-9012\n"),
		},
		{
			days: 7, mins: 400, from: addr("Juliana Ferreira", "juliana.ferreira@acme.com.br"),
			id:      "simple9.seed@lowmail.test",
			subject: "Fotos do evento",
			flags:   forwarded,
			body:    textQP("Oi Alice!\n\nAs fotos do evento de ontem já estão na pasta compartilhada.\nFicaram ótimas!\n\nJu\n"),
		},
		{
			days: 9, mins: 100, from: addr("Tom Becker", "tom@contoso.example"),
			id:      "simple10.seed@lowmail.test",
			subject: "Quick question about the API",
			flags:   answered,
			body:    text8Bit("Hi Alice,\n\nDoes the LowMail API support OAuth2 for IMAP, or only app passwords?\n\nThanks,\nTom\n"),
		},
		{
			days: 10, mins: 20, from: addr("Correios", "rastreamento@correios.example"),
			id:      "simple11.seed@lowmail.test",
			subject: "Objeto saiu para entrega",
			flags:   seen,
			body:    textQP("Seu objeto BR123456789BR saiu para entrega ao destinatário.\n"),
		},
		{
			days: 12, mins: 90, from: addr("Rafael Souza", "rafael.souza@acme.com.br"),
			id:      "simple12.seed@lowmail.test",
			subject: "Re: Orçamento do servidor",
			flags:   seen,
			body:    textQP("Alice,\n\nO orçamento do servidor novo ficou em R$ 18.500,00. Podemos aprovar?\n\nRafael\n"),
		},
		{
			days: 14, mins: 10, from: addr("Emily Chen", "emily.chen@fabrikam.example"),
			id:      "simple13.seed@lowmail.test",
			subject: "Conference talk accepted!",
			flags:   flagged,
			body:    text8Bit("Hi Alice,\n\nGreat news: your talk \"Building a lean email client in Rust\" was accepted for RustConf!\n\nCheers,\nEmily\n"),
		},
		{
			days: 18, mins: 30, from: addr("Administração Condomínio", "adm@condominio.example"),
			id:      "simple14.seed@lowmail.test",
			subject: "Aviso de manutenção do elevador",
			flags:   seen,
			body:    textQP("Prezados moradores,\n\nO elevador social estará em manutenção na terça-feira, das 9h às 17h.\n\nAdministração\n"),
		},
		{
			days: 20, mins: 80, from: addr("Gabriel Lima", "gabriel.lima@acme.com.br"),
			id:      "simple15.seed@lowmail.test",
			subject: "Revisão de código – módulo de busca",
			flags:   seen,
			body:    textQP("Oi Alice,\n\nDeixei alguns comentários no PR do módulo de busca. O principal é sobre normalização de acentos.\n\nGabriel\n"),
		},
		{
			days: 22, mins: 200, from: addr("Stripe", "receipts@stripe.example"),
			id:      "simple16.seed@lowmail.test",
			subject: "Your receipt from LowBloat",
			flags:   seen,
			body:    text8Bit("Receipt #1847-2203\n\nLowMail Pro (monthly) ... USD 9.00\nTotal ... USD 9.00\n"),
		},
		{
			days: 28, mins: 300, from: addr("Beatriz Rocha", "beatriz.rocha@gmail.example"),
			id:      "simple17.seed@lowmail.test",
			subject: "Convite: aniversário da Clara",
			flags:   seen,
			body:    textQP("Oi Alice!\n\nVai ter festinha de aniversário da Clara no sábado às 16h. Você vem?\n\nBeijos,\nBia\n"),
		},
		{
			days: 31, mins: 60, from: addr("Daniel Kim", "daniel@initech.example"),
			id:      "simple18.seed@lowmail.test",
			subject: "Re: Deployment checklist",
			flags:   answered,
			body:    text8Bit("Hi Alice,\n\nI added the rollback step to the deployment checklist. Please take a look.\n\nDaniel\n"),
		},
		{
			days: 37, mins: 90, from: addr("Marcos Vieira", "marcos.vieira@gmail.example"),
			id:      "simple19.seed@lowmail.test",
			subject: "Viagem para Floripa – roteiro",
			flags:   seen,
			body:    textQP("Alice,\n\nMontei um roteiro de 4 dias em Florianópolis: Lagoa da Conceição, Campeche e Santo Antônio de Lisboa.\n\nMarcos\n"),
		},
		{
			days: 42, mins: 40, from: addr("Olivia Brown", "olivia@initech.example"),
			id:      "simple20.seed@lowmail.test",
			subject: "Invoice #2024-118 overdue",
			flags:   unreadFlagged,
			body:    text8Bit("Hello,\n\nOur records show invoice #2024-118 is 15 days overdue. Please let us know if there is an issue.\n\nOlivia Brown\nAccounts Receivable\n"),
		},
		{
			days: 48, mins: 70, from: addr("Fernanda Dias", "fernanda.dias@acme.com.br"),
			id:      "simple21.seed@lowmail.test",
			subject: "Documentação do projeto atualizada",
			flags:   seen,
			body:    textQP("Pessoal,\n\nAtualizei a documentação com o novo fluxo de autenticação.\n\nFernanda\n"),
		},
		{
			days: 55, mins: 30, from: addr("Security", "security@lowmail.test"),
			id:      "simple22.seed@lowmail.test",
			subject: "Your verification code",
			flags:   seen,
			body:    text8Bit("Your verification code is 482913. It expires in 10 minutes.\n"),
		},
		{
			days: 63, mins: 10, from: addr("Eventos Tech", "inscricoes@eventostech.example"),
			id:      "simple23.seed@lowmail.test",
			subject: "Confirmação de inscrição no evento",
			flags:   seen,
			body:    textQP("Sua inscrição no Rust Summit Brasil está confirmada.\nData: 12 de dezembro, São Paulo.\n"),
		},
		{
			days: 70, mins: 120, from: addr("Gabriel Lima", "gabriel.lima@acme.com.br"),
			id:      "simple24.seed@lowmail.test",
			subject: "Re: Re: Fwd: Ideias para o roadmap",
			flags:   seen,
			body:    textQP("Gostei das ideias 2 e 5. A 3 parece cara para o próximo trimestre.\n"),
		},
		{
			days: 76, mins: 300, from: addr("Emily Chen", "emily.chen@fabrikam.example"),
			id:      "simple25.seed@lowmail.test",
			subject: "Weekly status report",
			flags:   seen,
			body:    text8Bit("Status: green.\n- Search indexing: done\n- Offline mode: in progress\n- Calendar: not started\n"),
		},
		{
			days: 82, mins: 30, from: addr("Cobrança", "cobranca@escola.example"),
			id:      "simple26.seed@lowmail.test",
			subject: "Lembrete de pagamento - boleto",
			flags:   seen,
			body:    textQP("O boleto da mensalidade vence em 3 dias. Linha digitável disponível no portal.\n"),
		},
		{
			days: 88, mins: 200, from: addr("Pesquisa", "pesquisa@lowmail.test"),
			id:      "simple27.seed@lowmail.test",
			subject: "Pesquisa de satisfação",
			flags:   seen,
			body:    textQP("Conte para nós como está sendo sua experiência com o LowMail. Leva 2 minutos!\n"),
		},
	}
}

// alternatives have a text and an HTML version.
func alternatives() []message {
	return []message{
		{
			days: 2, mins: 95, from: addr("Carla Mendes", "carla.mendes@acme.com.br"),
			id:      "alt0.seed@lowmail.test",
			subject: "Resumo semanal da equipe",
			flags:   seen,
			body: multipart("alternative", "alt-boundary-0",
				textQP("Oi pessoal,\n\nResumo da semana:\n- Sprint 14 concluída com 92% dos pontos\n- Deploy da versão 0.9 na sexta\n- Retrospectiva na segunda às 15h\n\nBom fim de semana!\nCarla\n"),
				html("<html><body><p>Oi pessoal,</p><p><b>Resumo da semana:</b></p><ul><li>Sprint 14 concluída com <b>92%</b> dos pontos</li><li>Deploy da versão 0.9 na sexta</li><li>Retrospectiva na segunda às 15h</li></ul><p>Bom fim de semana!<br>Carla</p></body></html>"),
			),
		},
		{
			days: 6, mins: 40, from: addr("Notion", "notify@notion.example"),
			id:      "alt1.seed@lowmail.test",
			subject: "Your weekly digest",
			flags:   seen,
			body: multipart("alternative", "alt-boundary-1",
				textQP("Here is what happened in LowMail HQ this week:\n\n- Roadmap Q4 was edited by Mariana\n- 4 new comments on \"Sync engine\"\n"),
				html(`<html><body><h2 style="font-family:sans-serif">Your weekly digest</h2><p>Here is what happened in <b>LowMail HQ</b> this week:</p><ul><li>Roadmap Q4 was edited by Mariana</li><li>4 new comments on <i>Sync engine</i></li></ul></body></html>`),
			),
		},
		{
			days: 0, mins: 75, from: addr("Slack", "notification@slack.example"),
			id:      "alt2.seed@lowmail.test",
			subject: "New messages in #lowmail-dev",
			body: multipart("alternative", "alt-boundary-2",
				textQP("You have 5 unread messages in #lowmail-dev.\n\nPedro: the IMAP IDLE fix is merged\nAna: great, deploying to staging\n"),
				html(`<html><body><p>You have <b>5 unread messages</b> in <a href="https://slack.example/lowmail-dev">#lowmail-dev</a>.</p><blockquote><b>Pedro:</b> the IMAP IDLE fix is merged<br><b>Ana:</b> great, deploying to staging</blockquote></body></html>`),
			),
		},
		{
			days: 12, mins: 300, from: addr("Banco Roxo", "fatura@bancoroxo.example"),
			id:      "alt3.seed@lowmail.test",
			subject: "Sua fatura fechou: R$ 1.284,90",
			flags:   seen,
			body: multipart("alternative", "alt-boundary-3",
				textQP("Olá, Alice!\n\nSua fatura de outubro fechou no valor de R$ 1.284,90.\nVencimento: dia 10.\n\nBanco Roxo\n"),
				html(`<html><body style="font-family:Arial"><h1 style="color:#820ad1">Sua fatura fechou</h1><p>Valor: <b>R$ 1.284,90</b></p><p>Vencimento: dia 10</p><p><a href="https://bancoroxo.example/fatura">Ver fatura</a></p></body></html>`),
			),
		},
		{
			days: 17, mins: 120, from: addr("Trello", "do-not-reply@trello.example"),
			id:      "alt4.seed@lowmail.test",
			subject: "3 cards due this week",
			flags:   seen,
			body: multipart("alternative", "alt-boundary-4",
				textQP("Cards due soon:\n- Ajustar layout da caixa de entrada (Wed)\n- Testes E2E do SMTP (Thu)\n- Revisar traduções (Fri)\n"),
				html("<html><body><h3>Cards due soon</h3><ol><li>Ajustar layout da caixa de entrada <i>(Wed)</i></li><li>Testes E2E do SMTP <i>(Thu)</i></li><li>Revisar traduções <i>(Fri)</i></li></ol></body></html>"),
			),
		},
		{
			days: 33, mins: 60, from: addr("Caixa de Arquivos", "share@arquivos.example"),
			id:      "alt5.seed@lowmail.test",
			subject: "Arquivos compartilhados com você",
			flags:   seen,
			body: multipart("alternative", "alt-boundary-5",
				textQP("Mariana Costa compartilhou a pasta \"Design LowMail\" com você.\nAcesse: https://arquivos.example/s/abc123\n"),
				html(`<html><body><p><b>Mariana Costa</b> compartilhou a pasta <b>Design LowMail</b> com você.</p><p><a href="https://arquivos.example/s/abc123">Abrir pasta</a></p></body></html>`),
			),
		},
	}
}

// newsletters have remote images, a tracking pixel and the header fields of a
// mailing list.
func newsletters() []message {
	return []message{
		{
			days: 1, mins: 400, from: addr("The Daily Byte", "newsletter@dailybyte.example"),
			id:      "news0.seed@lowmail.test",
			subject: "Rust 2.0 rumors, AI chips and more",
			extra:   newsletterFields("dailybyte.example", "https://dailybyte.example/unsubscribe?u=alice"),
			body: newsletter(0, "https://dailybyte.example/unsubscribe?u=alice",
				`<h1>The Daily Byte</h1><img src="https://images.dailybyte.example/hero-rust.jpg" width="600" alt="Rust"><h2>Rust 2.0 rumors</h2><p>Language team members discussed what a future edition could bring.</p><img src="https://images.dailybyte.example/chips.png" width="300" alt="Chips"><h2>AI chips everywhere</h2><p>New accelerators land in laptops this quarter.</p><p><a class="cta" href="https://dailybyte.example/read">Read more</a></p>`),
		},
		{
			days: 9, mins: 500, from: addr("Café com Código", "ola@cafecomcodigo.example"),
			id:      "news1.seed@lowmail.test",
			subject: "☕ Café com Código #87: async em Rust sem mistérios",
			extra:   newsletterFields("cafecomcodigo.example", "https://cafecomcodigo.example/descadastrar?e=alice"),
			flags:   seen,
			body: newsletter(1, "https://cafecomcodigo.example/descadastrar?e=alice",
				`<h1>Café com Código #87</h1><img src="https://cdn.cafecomcodigo.example/capa-87.png" width="600" alt="Capa"><p>Nesta edição: <b>async em Rust sem mistérios</b>, dicas de Tokio e uma entrevista com quem mantém um cliente de e-mail open source.</p><p><a class="cta" href="https://cafecomcodigo.example/87">Ler a edição completa</a></p>`),
		},
		{
			days: 21, mins: 610, from: addr("Loja Exemplo", "ofertas@lojaexemplo.example"),
			id:      "news2.seed@lowmail.test",
			subject: "Ofertas da semana – até 60% off",
			extra:   newsletterFields("lojaexemplo.example", "https://lojaexemplo.example/unsub/alice"),
			body: newsletter(2, "https://lojaexemplo.example/unsub/alice",
				`<h1>Ofertas da semana</h1><table width="100%"><tr><td><img src="https://img.lojaexemplo.example/fone.jpg" width="180" alt="Fone"><p>Fone Bluetooth<br><b>R$ 129,90</b></p></td><td><img src="https://img.lojaexemplo.example/teclado.jpg" width="180" alt="Teclado"><p>Teclado mecânico<br><b>R$ 349,00</b></p></td></tr></table><p><a class="cta" href="https://lojaexemplo.example/ofertas">Ver todas as ofertas</a></p>`),
		},
		{
			days: 45, mins: 180, from: addr("Product Hunt Daily", "hello@producthunt.example"),
			id:      "news3.seed@lowmail.test",
			subject: "Top 5 products today",
			extra:   newsletterFields("producthunt.example", "https://producthunt.example/unsubscribe"),
			flags:   seen,
			body: newsletter(3, "https://producthunt.example/unsubscribe",
				`<h1>Top 5 products today</h1><ol><li><img src="https://ph-files.example/1.png" width="40"> LowMail - a lean email client</li><li><img src="https://ph-files.example/2.png" width="40"> NoteFlow</li><li>PixelPal</li><li>QueueCat</li><li>Shipyard</li></ol>`),
		},
	}
}

func newsletterFields(domain, unsubscribe string) string {
	return "List-Unsubscribe: <" + unsubscribe + ">, <mailto:unsubscribe@" + domain + ">\r\n" +
		"List-Unsubscribe-Post: List-Unsubscribe=One-Click\r\n" +
		"List-Id: <news." + domain + ">\r\n" +
		"Precedence: bulk\r\n"
}

// newsletter is a page around the content. Every second one also has a text.
func newsletter(n int, unsubscribe, content string) string {
	number := strconv.Itoa(n)
	page := html(`<!DOCTYPE html>
<html>
<head>
<meta charset="utf-8">
<style>
  body { margin:0; background:#f4f4f7; font-family:Helvetica,Arial,sans-serif; }
  .wrap { max-width:600px; margin:0 auto; background:#ffffff; }
  h1 { color:#1a1a2e; font-size:24px; }
  .cta { background:#e94560; color:#fff; padding:12px 20px; border-radius:4px; text-decoration:none; }
  .muted { color:#888; font-size:12px; }
</style>
</head>
<body>
<div class="wrap">
` + content + `
<p class="muted">Você recebeu este e-mail porque se inscreveu. <a href="` + unsubscribe + `">Descadastrar</a></p>
</div>
<img src="https://track.example/open.gif?n=` + number + `" width="1" height="1" alt="">
</body>
</html>
`)
	if n%2 == 0 {
		return page
	}
	return multipart("alternative", "news-boundary-"+number, textQP("Veja esta edição no navegador: https://cafecomcodigo.example/87\n"), page)
}
