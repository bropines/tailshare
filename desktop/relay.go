// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/bropines/tailshare/relay/client"
)

func relayTools() []toolSpec {
	var specs []toolSpec
	add := func(id, en, ru, help, desc string, fields ...toolField) {
		specs = append(specs, toolSpec{id, "Offline relay", "Ретранслятор", en, ru, help, desc, fields, true, false})
	}
	folder := toolField{"folder", "folder", "Private folder", "Личная папка", "", false}
	origin := textField("url", "Trusted HTTPS origin", "Проверенный адрес HTTPS")
	add("relay-keygen", "Create recipient key", "Создать ключ получателя", "Creates recipient.key in this folder. Share only the displayed public key.", "Создаёт recipient.key в этой папке. Передавайте только показанный открытый ключ.", folder)
	add("relay-send", "Deposit encrypted file", "Отправить через сервер", "Verify the server and public key separately. Share the returned ID and digest securely. A receipt only confirms storage.", "Сверьте адрес сервера и открытый ключ. Передайте ID и хеш по защищённому каналу. ID подтверждает только загрузку на сервер.", origin,
		toolField{"token", "file", "Deposit token file", "Файл токена отправки", "", false},
		textField("recipient", "Recipient public key (age1…)", "Открытый ключ получателя (age1…)"),
		toolField{"file", "file", "File", "Файл", "", false})
	add("relay-receive", "Receive encrypted file", "Получить с сервера", "Verify the server and sender independently. Use the sender’s SHA-256. Use a new filename.", "Сверьте адрес сервера и личность отправителя отдельно. Укажите новое имя файла. Введите SHA-256 от отправителя.", origin,
		toolField{"token", "file", "Download token file", "Файл токена приёма", "", false},
		toolField{"identity", "file", "Private key file", "Файл закрытого ключа", "", false},
		textField("id", "Object ID", "ID объекта"), textField("sha256", "Expected SHA-256", "SHA-256 от отправителя"), folder, textField("name", "New filename", "Новое имя файла"), numberField("limit", "Maximum MiB", "Лимит, МиБ", "1024"))
	return specs
}

func executeRelay(ctx context.Context, c uiCommand, out io.Writer) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	o := c.Options
	switch c.Value {
	case "relay-keygen":
		public, err := client.Generate(filepath.Join(o["folder"], "recipient.key"), true)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(out, public)
		return err
	case "relay-send", "relay-receive":
	default:
		return errUsage
	}
	token, err := client.Token(o["token"])
	if err != nil {
		return err
	}
	relay, err := client.New(o["url"], token, nil)
	if err != nil {
		return err
	}
	if c.Value == "relay-send" {
		id, digest, err := relay.SendWithDigest(ctx, o["file"], o["recipient"])
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(out, "ID  %s\nSHA-256  %s\n", id, digest)
		return err
	}
	name := o["name"]
	if !filepath.IsLocal(name) || strings.ContainsAny(name, "/\\:\x00") || strings.HasSuffix(name, ".") || strings.TrimSpace(name) != name {
		return errors.New("expected a new filename without a path")
	}
	limit, err := strconv.ParseUint(o["limit"], 10, 21)
	if err != nil || limit == 0 || limit > 1<<20 {
		return errUsage
	}
	identity, err := client.Private(o["identity"])
	if err != nil {
		return err
	}
	return relay.ReceiveVerified(ctx, o["id"], identity, filepath.Join(o["folder"], name), int64(limit)<<20, o["sha256"], markDownload)
}
