package provider

type EmailMessage struct {
	From    string
	To      string
	Subject string
	Text    string
	HTML    string
	// Headers are extra headers, such as List-Unsubscribe. SMTP and Mailgun
	// send them, as does any provider registered with RegisterEmailSender that
	// reads them; SafeHeaders gives the ones that may be written.
	Headers map[string]string
}

type SMSMessage struct {
	From    string
	To      string
	Subject string
	Text    string
	HTML    string
	// Once keeps the message from the next provider when one was reached and gave no answer: it is
	// then never sent twice, and may not arrive. Off, the next is tried.
	Once bool
}

type WebMessage struct {
	To      string
	Subject string
	HTML    string
}

type MobileMessage struct {
	To      string
	Subject string
	Body    string
}

type ChannelResult struct {
	Channel string
	Status  bool
}
