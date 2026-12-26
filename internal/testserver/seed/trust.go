package seed

import "github.com/LowBloat/LowMail/internal/testserver/pgpdemo"

// trustSignals are for the warnings about a message. The server that has
// received them is mx.lowmail.test.
func trustSignals() []message {
	page := func(body string) string {
		return html(`<html><body style="font-family:Arial,sans-serif">` + body + "</body></html>")
	}
	return []message{
		{
			// DMARC has failed. The field from another server that says it has
			// passed is forged.
			days: 0, mins: 25, from: addr("Banco Roxo", "fatura@bancoroxo.example"),
			id:      "trust-dmarc.seed@lowmail.test",
			subject: "Sua fatura venceu: regularize hoje",
			extra: "Authentication-Results: mx.lowmail.test; spf=fail (sender IP is 203.0.113.7) smtp.mailfrom=bancoroxo.example; dkim=fail (signature did not verify) header.d=bancoroxo.example; dmarc=fail (p=reject) header.from=bancoroxo.example\r\n" +
				"Authentication-Results: mail.bancoroxo.example; spf=pass; dkim=pass; dmarc=pass\r\n",
			body: multipart("alternative", "trust-dmarc",
				textQP("Fatura em atraso. Pague em https://bancoroxo-pagamentos.example/fatura\n"),
				page(`<h2>Fatura em atraso</h2><p>Evite o bloqueio do seu cartão: regularize o pagamento ainda hoje.</p><p><a href="https://bancoroxo-pagamentos.example/fatura">Pagar fatura</a></p>`),
			),
		},
		{
			// The name shows another address, and answers go to a third one.
			days: 0, mins: 50, from: addr("suporte@bancoroxo.example", "atendimento@central-roxo.example"),
			id:      "trust-display.seed@lowmail.test",
			subject: "Atualize seus dados cadastrais",
			extra: "Authentication-Results: mx.lowmail.test; spf=pass smtp.mailfrom=central-roxo.example; dkim=none; dmarc=none header.from=central-roxo.example\r\n" +
				"Reply-To: atendimento.roxo@gmail.example\r\n",
			body: textQP("Prezado cliente,\n\nPrecisamos que você confirme seus dados respondendo este e-mail com CPF e senha do cartão.\n\nSuporte\n"),
		},
		{
			// A domain that looks like the user's own.
			days: 0, mins: 95, from: addr("Equipe LowMail", "seguranca@1owmail.test"),
			id:      "trust-lookalike.seed@lowmail.test",
			subject: "Sua caixa de entrada está cheia",
			extra:   "Authentication-Results: mx.lowmail.test; spf=pass smtp.mailfrom=1owmail.test; dkim=pass header.d=1owmail.test; dmarc=pass header.from=1owmail.test\r\n",
			body:    page(`<p>Sua caixa de entrada atingiu 99% do espaço. Novas mensagens serão recusadas.</p><p><a href="https://1owmail.test/espaco">Liberar espaço agora</a></p>`),
		},
		{
			// The text of a link is one address and the link opens another.
			days: 1, mins: 15, from: addr("Caixa de Arquivos", "share@arquivos.example"),
			id:      "trust-link.seed@lowmail.test",
			subject: "Documento compartilhado: contrato.pdf",
			extra:   "Authentication-Results: mx.lowmail.test; spf=pass smtp.mailfrom=arquivos.example; dkim=pass header.d=arquivos.example; dmarc=pass header.from=arquivos.example\r\n",
			body:    page(`<p><b>Mariana Costa</b> compartilhou <b>contrato.pdf</b> com você.</p><p>Abra em <a href="https://arquivos-login.example/s/abc123">https://arquivos.example/s/abc123</a></p><p>Ajuda: <a href="https://www.arquivos.example/ajuda">arquivos.example/ajuda</a></p>`),
		},
		{
			// Tracking pixels: one of a known tracker, 1x1, and a hidden one.
			days: 1, mins: 300, from: addr("Loja Exemplo", "ofertas@lojaexemplo.example"),
			id:      "trust-tracker.seed@lowmail.test",
			subject: "Black Friday: tudo pela metade",
			extra: "Authentication-Results: mx.lowmail.test; spf=pass smtp.mailfrom=lojaexemplo.example; dkim=pass header.d=lojaexemplo.example; dmarc=pass header.from=lojaexemplo.example\r\n" +
				"List-Id: <ofertas.lojaexemplo.example>\r\n" +
				"List-Unsubscribe: <https://lojaexemplo.example/unsub/alice>\r\n" +
				"Precedence: bulk\r\n",
			body: page(`<h1>Black Friday</h1><img src="https://img.lojaexemplo.example/black-friday.jpg" width="600" alt="Black Friday"><p>Tudo pela metade até domingo.</p><p><a href="https://lojaexemplo.example/ofertas">Ver ofertas</a></p><img src="https://u1234.ct.sendgrid.net/wf/open?upn=abc" width="1" height="1" alt=""><img src="https://lojaexemplo.example/px.gif?id=42" style="display:none" alt="">`),
		},
	}
}

// openPGP is mail from Bob: encrypted, signed, changed after it was signed,
// encrypted without MIME, and his key. Alice can read it once she has
// imported her demo key, with the passphrase of package pgpdemo.
func openPGP() []message {
	bob := addr("Bob", "bob@lowmail.test")
	autocrypt := crlf(pgpdemo.BobAutocrypt)
	return []message{
		{
			days: 2, mins: 190, from: bob,
			id:      "pgp-encrypted.seed@lowmail.test",
			subject: "Plano do projeto Aurora (criptografado)",
			extra:   autocrypt,
			flags:   seen,
			body:    crlf(pgpdemo.Encrypted),
		},
		{
			days: 2, mins: 200, from: bob,
			id:      "pgp-signed.seed@lowmail.test",
			subject: "Notas da reunião (assinada)",
			extra:   autocrypt,
			flags:   seen,
			body:    crlf(pgpdemo.Signed),
		},
		{
			days: 2, mins: 210, from: bob,
			id:      "pgp-tampered.seed@lowmail.test",
			subject: "Notas da reunião (alterada)",
			extra:   autocrypt,
			flags:   seen,
			body:    crlf(pgpdemo.Tampered),
		},
		{
			days: 2, mins: 220, from: bob,
			id:      "pgp-inline.seed@lowmail.test",
			subject: "Senha do Wi-Fi (PGP inline)",
			extra:   autocrypt,
			flags:   seen,
			body:    "Content-Type: text/plain; charset=us-ascii\r\nContent-Transfer-Encoding: 7bit\r\n\r\n" + crlf(pgpdemo.Inline+"\n"),
		},
		{
			days: 2, mins: 230, from: bob,
			id:      "pgp-key.seed@lowmail.test",
			subject: "Minha chave pública OpenPGP",
			flags:   seen,
			body: multipart("mixed", "pgp-key",
				textQP("Oi Alice,\n\nSegue em anexo a minha chave pública OpenPGP.\n\nBob\n"),
				attachment("application/pgp-keys", "OpenPGP_bob.asc", pgpdemo.BobPublicKey),
			),
		},
	}
}
