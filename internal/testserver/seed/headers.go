package seed

import (
	"encoding/base64"
	"strings"
)

// thread is a conversation; the owner's own answer is in Sent.
func (o owner) thread() []message {
	const (
		first, second = "migracao-1.seed@acme.com.br", "migracao-2.seed@acme.com.br"
		third, fourth = "migracao-3.seed@acme.com.br", "migracao-4.seed@acme.com.br"
		subject       = "Migração do servidor de e-mail"
	)
	carlos := addr("Carlos Pereira", "carlos.pereira@acme.com.br")
	mariana := addr("Mariana Costa", "mariana.costa@acme.com.br")
	return []message{
		{
			days: 5, mins: 600, from: carlos, to: o.addr + ", " + mariana,
			id:      first,
			subject: subject,
			flags:   answered,
			body:    textQP("Pessoal,\n\nVamos migrar o servidor de e-mail no próximo sábado, das 8h às 12h.\nDurante a janela o IMAP ficará indisponível.\n\nAlguma objeção?\n\nCarlos\n"),
		},
		{
			days: 5, mins: 420, from: mariana, to: o.addr + ", " + carlos,
			id:      second,
			subject: "Re: " + subject,
			extra:   replyFields(first),
			flags:   seen,
			body:    textQP("Sem objeções. Só precisamos avisar o time de suporte.\n\nMariana\n\nEm sex., Carlos Pereira escreveu:\n> Vamos migrar o servidor de e-mail no próximo sábado, das 8h às 12h.\n"),
		},
		{
			days: 4, mins: 900, from: carlos, to: o.addr + ", " + mariana,
			id:      third,
			subject: "Re: " + subject,
			extra:   replyFields(first, second),
			flags:   seen,
			body:    textQP("Avisado. Também vou deixar um aviso no status page.\n\n> Sem objeções. Só precisamos avisar o time de suporte.\n"),
		},
		{
			days: 3, mins: 100, from: mariana, to: o.addr + ", " + carlos,
			id:      fourth,
			subject: "Re: " + subject,
			extra:   replyFields(first, second, third),
			body:    textQP("Perfeito! Migração concluída com sucesso, todos os clientes reconectaram.\n\n> Avisado. Também vou deixar um aviso no status page.\n"),
		},
		{
			mailbox: "Sent",
			days:    5, mins: 500, from: o.addr, to: carlos + ", " + mariana,
			id:      "migracao-alice.seed@lowmail.test",
			subject: "Re: " + subject,
			extra:   replyFields(first),
			flags:   seen,
			body:    textQP("Por mim tudo certo. Posso ajudar com os testes depois da janela.\n\nAlice\n"),
		},
	}
}

// replyFields are for an answer to the last of the messages.
func replyFields(ids ...string) string {
	return "In-Reply-To: <" + ids[len(ids)-1] + ">\r\nReferences: <" + strings.Join(ids, ">\r\n <") + ">\r\n"
}

// encodings are the ways to write letters that are not ASCII.
func encodings() []message {
	encode := func(text string) string { return base64.StdEncoding.EncodeToString([]byte(text)) }
	return []message{
		{
			days: 10, mins: 200, from: addr("Patrícia Lopes", "patricia.lopes@acme.com.br"),
			id:      "vendas.seed@acme.com.br",
			subject: "=?UTF-8?B?" + encode("Relatório mensal de vendas – março") + "?=",
			flags:   seen,
			body:    textQP("Olá Alice,\n\nO relatório de vendas de março mostra crescimento de 18% em relação a fevereiro.\nDetalhes na reunião de quinta.\n\nPatrícia\n"),
		},
		{
			days: 13, mins: 50, from: "=?ISO-8859-1?Q?Loja_A=E7=E3o?= <contato@lojaacao.example>",
			id:      "promo.seed@lojaacao.example",
			subject: "=?ISO-8859-1?Q?Promo=E7=E3o_de_ver=E3o:_frete_gr=E1tis?=",
			body:    text8Bit("Aproveite a promocao de verao com frete gratis em todo o site.\n"),
		},
		{
			days: 16, mins: 15, from: "=?UTF-8?Q?Jo=C3=A3o_Gon=C3=A7alves?= <joao.goncalves@consultoria.example>",
			id:      "proposta.seed@consultoria.example",
			subject: "Proposta comercial",
			flags:   flagged,
			body:    textQP("Prezada Alice,\n\nConforme conversamos, envio a proposta comercial para a consultoria de migração.\nValor total: R$ 48.000,00 em 3 parcelas.\n\nAtenciosamente,\nJoão Gonçalves\n"),
		},
		{
			days: 19, mins: 333, from: "=?ISO-8859-1?B?" + encode(latin1("José Antônio")) + "?= <jose.antonio@cooperativa.example>",
			id:      "informacoes.seed@cooperativa.example",
			subject: "=?ISO-8859-1?B?" + encode(latin1("Informações importantes sobre a assembléia")) + "?=",
			flags:   seen,
			body:    text8Bit("Prezados cooperados, a assembleia sera no dia 20, as 18h.\n"),
		},
		{
			days: 23, mins: 250, from: addr("Síndico", "sindico@condominio.example"),
			id:      "ata.seed@condominio.example",
			subject: "=?ISO-8859-1?Q?Ata_da_reuni=E3o_de_condom=EDnio?=",
			flags:   seen,
			body: "Content-Type: text/plain; charset=ISO-8859-1\r\nContent-Transfer-Encoding: 8bit\r\n\r\n" +
				latin1(crlf("Ata da reunião ordinária\n\nPauta:\n1. Manutenção do elevador - aprovada\n2. Pintura da fachada - orçamento em análise\n3. Horário da piscina: das 8h às 22h\n\nAção: síndico enviará cotações até o próximo mês.\n")),
		},
	}
}

// specialHeaders have header fields that a mail program has to treat with
// care.
func specialHeaders() []message {
	var team []string
	for _, person := range [][2]string{
		{"Pedro Almeida", "pedro.almeida"},
		{"Ana Ribeiro", "ana.ribeiro"},
		{"Lucas Martins", "lucas.martins"},
		{"Juliana Ferreira", "juliana.ferreira"},
		{"Rafael Souza", "rafael.souza"},
		{"Beatriz Rocha", "beatriz.rocha"},
		{"Gabriel Lima", "gabriel.lima"},
		{"Fernanda Dias", "fernanda.dias"},
		{"Marcos Vieira", "marcos.vieira"},
		{"Carla Mendes", "carla.mendes"},
		{"Daniel Kim", "daniel.kim"},
		{"Emily Chen", "emily.chen"},
		{"Tom Becker", "tom.becker"},
		{"Olivia Brown", "olivia.brown"},
	} {
		team = append(team, addr(person[0], person[1]+"@acme.com.br"))
	}
	return []message{
		{
			// A subject of several lines.
			days: 8, mins: 240, from: addr("Compliance", "compliance@acme.com.br"),
			id:      "longsubject.seed@acme.com.br",
			subject: "Atualização importante sobre a política de privacidade, termos de uso, retenção de dados e as novas integrações com provedores de identidade que entram em vigor no próximo trimestre",
			flags:   seen,
			body:    textQP("Olá,\n\nLeia com atenção as mudanças descritas no assunto deste e-mail.\n\nEquipe de Compliance\n"),
		},
		{
			// Answers go to somebody else.
			days: 1, mins: 200, from: addr("Site LowMail", "no-reply@lowmail.test"),
			id:      "contato.seed@lowmail.test",
			subject: "Novo contato pelo formulário do site",
			extra:   "Reply-To: " + addr("Fernanda Souza", "fernanda.souza@gmail.example") + "\r\n",
			body:    textQP("Nome: Fernanda Souza\nE-mail: fernanda.souza@gmail.example\nMensagem: Gostaria de saber se o LowMail funciona com Exchange.\n\n(responda este e-mail para falar diretamente com a pessoa)\n"),
		},
		{
			// A message to a mailing list.
			days: 3, mins: 700, from: addr("Bruno Teixeira", "bruno.t@devs.example"), to: "rust-br@lists.example",
			id:      "rustbr.seed@devs.example",
			subject: "[rust-br] Dúvida sobre async traits",
			extra: "List-Id: Rust Brasil <rust-br.lists.example>\r\n" +
				"List-Unsubscribe: <mailto:rust-br-leave@lists.example>, <https://lists.example/rust-br/unsubscribe>\r\n" +
				"List-Post: <mailto:rust-br@lists.example>\r\n" +
				"Precedence: list\r\n",
			flags: seen,
			body:  textQP("Pessoal, alguém já usou async fn em traits com dyn dispatch em produção?\nQuais crates vocês recomendam?\n\nBruno\n"),
		},
		{
			days: 6, mins: 500, from: addr("Mariana Costa", "mariana.costa@acme.com.br"),
			id:      "atlas.seed@acme.com.br",
			subject: "Kickoff do projeto Atlas",
			extra:   "Cc: " + strings.Join(team, ",\r\n ") + "\r\n",
			flags:   flagged,
			body:    textQP("Olá a todos,\n\nO kickoff do projeto Atlas será na terça às 10h, auditório principal.\nPauta: objetivos, cronograma e papéis.\n\nMariana\n"),
		},
		{
			// Every way to unsubscribe: one click (RFC 8058), and a mailto
			// with a subject and a text.
			days: 2, mins: 300, from: addr("LowMail Semanal", "semanal@lowmail-news.example"),
			id:      "semanal.seed@lowmail-news.example",
			subject: "LowMail Semanal: cancelar inscrição com um clique",
			extra: "List-Id: LowMail Semanal <semanal.lowmail-news.example>\r\n" +
				"List-Unsubscribe: <mailto:sair@lowmail-news.example?subject=unsubscribe%20semanal&body=Remover%20alice%40lowmail.test>,\r\n" +
				" <https://lowmail-news.example/u/one-click?t=a1b2c3>\r\n" +
				"List-Unsubscribe-Post: List-Unsubscribe=One-Click\r\n" +
				"Precedence: bulk\r\n",
			body: textQP("Olá,\n\nEsta edição traz os cabeçalhos List-Unsubscribe e List-Unsubscribe-Post.\nO LowMail cancela a inscrição sem abrir página nenhuma.\n\nAté a próxima!\n"),
		},
		{
			// Only a page to unsubscribe.
			days: 12, mins: 420, from: addr("Eventos Tech", "agenda@eventos-tech.example"),
			id:      "eventos.seed@eventos-tech.example",
			subject: "Agenda de eventos de dezembro",
			extra:   "List-Unsubscribe: <https://eventos-tech.example/preferencias?u=alice>\r\nPrecedence: bulk\r\n",
			flags:   seen,
			body:    textQP("Confira os encontros e conferências deste mês.\n\nPara deixar de receber, use a página de preferências.\n"),
		},
		{
			// From another account of this server.
			days: 0, mins: 20, from: addr("Bob", "bob@lowmail.test"),
			id:      "bob-test.seed@lowmail.test",
			subject: "Testando o LowMail",
			body:    text8Bit("Oi Alice, este é um e-mail interno enviado entre contas do servidor de testes.\n\nBob\n"),
		},
	}
}
