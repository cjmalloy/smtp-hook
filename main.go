package main

import (
	"encoding/base64"
	"errors"
	"flag"
	"fmt"
	"io/ioutil"
	"log"
	"net/mail"
	"strings"
	"time"

	"github.com/alash3al/go-smtpsrv"
	"github.com/go-resty/resty/v2"
)

func main() {
	flag.Parse()
	fmt.Println(smtpsrv.ListenAndServe(serverConfig()))
}

func serverConfig() *smtpsrv.ServerConfig {
	return &smtpsrv.ServerConfig{
		ReadTimeout:     time.Duration(*flagReadTimeout) * time.Second,
		WriteTimeout:    time.Duration(*flagWriteTimeout) * time.Second,
		ListenAddr:      *flagListenAddr,
		MaxMessageBytes: int(*flagMaxMessageSize),
		BannerDomain:    *flagServerName,
		Handler:         handler,
	}
}

func handler(c *smtpsrv.Context) error {
	msg, err := c.Parse()
	if err != nil {
		return errors.New("Cannot read your message: " + err.Error())
	}

	spfResult, _, _ := c.SPF()

	jsonData := EmailMessage{
		ID:            msg.MessageID,
		Date:          msg.Date.String(),
		References:    msg.References,
		SPFResult:     spfResult.String(),
		ResentDate:    msg.ResentDate.String(),
		ResentID:      msg.ResentMessageID,
		Subject:       msg.Subject,
		Attachments:   []*EmailAttachment{},
		EmbeddedFiles: []*EmailEmbeddedFile{},
	}

	jsonData.Body.HTML = string(msg.HTMLBody)
	jsonData.Body.Text = string(msg.TextBody)

	jsonData.Addresses.From = transformStdAddressToEmailAddress([]*mail.Address{c.From()})[0]
	jsonData.Addresses.To = transformStdAddressToEmailAddress([]*mail.Address{c.To()})[0]

	if !allowedDomain(jsonData.Addresses.To.Address, *flagDomain) {
		log.Println("domain not allowed")
		log.Println(*flagDomain)
		return errors.New("Unauthorized TO domain")
	}

	jsonData.Addresses.Cc = transformStdAddressToEmailAddress(msg.Cc)
	jsonData.Addresses.Bcc = transformStdAddressToEmailAddress(msg.Bcc)
	jsonData.Addresses.ReplyTo = transformStdAddressToEmailAddress(msg.ReplyTo)
	jsonData.Addresses.InReplyTo = msg.InReplyTo

	if resentFrom := transformStdAddressToEmailAddress(msg.ResentFrom); len(resentFrom) > 0 {
		jsonData.Addresses.ResentFrom = resentFrom[0]
	}

	jsonData.Addresses.ResentTo = transformStdAddressToEmailAddress(msg.ResentTo)
	jsonData.Addresses.ResentCc = transformStdAddressToEmailAddress(msg.ResentCc)
	jsonData.Addresses.ResentBcc = transformStdAddressToEmailAddress(msg.ResentBcc)

	for _, a := range msg.Attachments {
		data, _ := ioutil.ReadAll(a.Data)
		jsonData.Attachments = append(jsonData.Attachments, &EmailAttachment{
			Filename:    a.Filename,
			ContentType: a.ContentType,
			Data:        base64.StdEncoding.EncodeToString(data),
		})
	}

	for _, a := range msg.EmbeddedFiles {
		data, _ := ioutil.ReadAll(a.Data)
		jsonData.EmbeddedFiles = append(jsonData.EmbeddedFiles, &EmailEmbeddedFile{
			CID:         a.CID,
			ContentType: a.ContentType,
			Data:        base64.StdEncoding.EncodeToString(data),
		})
	}

	req := resty.New().R()
	req.SetHeader("Content-Type", "application/json")
	req.SetHeaders(parseHeaders(*headers))
	resp, err := req.SetBody(jsonData).Post(*flagWebhook)
	if err != nil {
		log.Println(err)
		return errors.New("E1: Cannot accept your message due to internal error, please report that to our engineers")
	} else if resp.StatusCode() != 200 {
		log.Println(resp.Status())
		return errors.New("E2: Cannot accept your message due to internal error, please report that to our engineers")
	}

	return nil
}

// parseHeaders parses "Header:value,Other-Header:value" into a header map.
func parseHeaders(raw string) map[string]string {
	ret := map[string]string{}
	for _, h := range strings.Split(raw, ",") {
		parts := strings.SplitN(h, ":", 2)
		if len(parts) == 2 {
			ret[strings.TrimSpace(parts[0])] = strings.TrimSpace(parts[1])
		}
	}
	return ret
}

// allowedDomain reports whether addr belongs to domain, or true if no domain is configured.
func allowedDomain(addr, domain string) bool {
	if domain == "" {
		return true
	}
	parts := strings.Split(addr, "@")
	return len(parts) >= 2 && parts[1] == domain
}
