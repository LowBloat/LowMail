package seed

// withAttachments has attachments of several types, and the ways in which
// programs put files into the text of a message.
func withAttachments() []message {
	return []message{
		{
			days: 4, mins: 130, from: addr("Ana Ribeiro", "ana.ribeiro@juridico.example"),
			id:      "contrato.seed@juridico.example",
			subject: "Contrato revisado em anexo",
			flags:   flagged,
			body: multipart("mixed", "mixed-contrato",
				textQP("Olá Alice,\n\nSegue em anexo o contrato revisado com as alterações da cláusula 7.\nPor favor, confirme até quinta-feira.\n\nAtenciosamente,\nAna Ribeiro\nDepartamento Jurídico\n"),
				attachment("application/pdf", "contrato-revisado.pdf", pdf("Contrato LowMail - revisao 3")),
			),
		},
		{
			days: 7, mins: 20, from: addr("Lucas Martins", "lucas.martins@acme.com.br"),
			id:      "screenshot.seed@acme.com.br",
			subject: "Screenshot do bug na lista de mensagens",
			flags:   seen,
			body: multipart("mixed", "mixed-screenshot",
				textQP("Oi Alice,\n\nO bug aparece quando a lista tem mais de 500 mensagens. Print em anexo.\n\nLucas\n"),
				attachment("image/png", "bug-lista.png", gradientPNG()),
			),
		},
		{
			days: 11, mins: 45, from: addr("Monitoramento", "alertas@infra.example"),
			id:      "logs.seed@infra.example",
			subject: "Logs do servidor - incidente 4521",
			flags:   seen,
			body: multipart("mixed", "mixed-logs",
				text8Bit("Segue o log do incidente 4521 para análise.\n"),
				attachment("text/plain; charset=utf-8", "servidor.log.txt", crlf(`2025-10-01T10:00:01Z INFO  imap: connected to imap.lowmail.test:993
2025-10-01T10:00:02Z INFO  imap: selected INBOX (1234 messages)
2025-10-01T10:00:05Z WARN  sync: slow FETCH (2.3s)
2025-10-01T10:00:09Z ERROR smtp: 451 4.7.1 try again later
`)),
			),
		},
		{
			days: 15, mins: 300, from: addr("Financeiro", "financeiro@acme.com.br"),
			id:      "despesas.seed@acme.com.br",
			subject: "Planilha de despesas – setembro",
			flags:   answered,
			body: multipart("mixed", "mixed-csv",
				textQP("Olá,\n\nAnexamos a planilha de despesas de setembro para conferência.\n\nEquipe Financeira\n"),
				attachment("text/csv; charset=utf-8", "despesas-setembro.csv", crlf(`data;categoria;descricao;valor
2025-09-02;Transporte;Uber aeroporto;68,40
2025-09-05;Alimentação;Almoço com cliente;142,00
2025-09-12;Software;Licença IDE;299,00
2025-09-20;Hospedagem;Hotel São Paulo;520,00
`)),
			),
		},
		{
			days: 26, mins: 90, from: addr("Pedro Almeida", "pedro.almeida@acme.com.br"),
			id:      "backup.seed@acme.com.br",
			subject: "Backup do projeto (zip)",
			flags:   seen,
			body: multipart("mixed", "mixed-zip",
				text8Bit("Alice, segue o backup compactado do projeto antes da migração.\n\nPedro\n"),
				attachment("application/zip", "lowmail-backup.zip", zipBlob(4096)),
			),
		},
		{
			// An image in the HTML (cid:), which makes a multipart/related
			// inside the multipart/alternative.
			days: 2, mins: 30, from: addr("Equipe LowMail", "eventos@lowmail.test"),
			id:      "convite.seed@lowmail.test",
			subject: "Convite: lançamento do LowMail 1.0",
			flags:   unreadFlagged,
			body: multipart("alternative", "alt-convite",
				textQP("Lançamento do LowMail 1.0\n\nVocê está convidada para o lançamento no dia 15 de novembro, às 19h.\n"),
				multipart("related", "related-convite",
					html(`<html><body style="font-family:sans-serif"><p><img src="cid:logo@lowmail.test" alt="LowMail" width="64" height="64"></p><h1>Lançamento do LowMail 1.0</h1><p>Você está convidada para o lançamento no dia <b>15 de novembro</b>, às 19h.</p><p>Confirme sua presença respondendo este e-mail.</p></body></html>`),
					file("image/png", "inline", "logo.png", "Content-ID: <logo@lowmail.test>\r\n", logoPNG()),
				),
			),
		},
		{
			// Apple Mail puts a file between two pieces of HTML.
			days: 9, mins: 200, from: addr("Rafael Souza", "rafael.souza@acme.com.br"),
			id:      "orcamento.seed@acme.com.br",
			subject: "Orçamento no corpo do e-mail",
			flags:   seen,
			body: multipart("alternative", "apple-alt",
				textQP("Oi Alice, segue o orçamento.\n\nAbraço,\nRafael\n"),
				multipart("mixed", "apple-mixed",
					html("<html><body><p>Oi Alice, segue o orçamento:</p></body></html>"),
					file("application/pdf", "inline", "orcamento.pdf", "", pdf("Orcamento 2025")),
					html("<html><body><p>Abraço,<br>Rafael</p></body></html>"),
				),
			),
		},
		{
			// Some phones send an image as the whole message.
			days: 13, mins: 15, from: addr("Lucas Martins", "lucas.martins@acme.com.br"),
			id:      "foto.seed@acme.com.br",
			subject: "Foto do quadro",
			flags:   seen,
			body:    "Content-Type: image/png\r\nContent-Transfer-Encoding: base64\r\n\r\n" + base64Lines(gradientPNG()),
		},
	}
}
