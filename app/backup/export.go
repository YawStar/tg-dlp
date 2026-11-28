package backup

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/gotd/td/tg"

	"tg-dlp/pkg/telegram"
)

// ExportedMessage represents a single message in the backup.
type ExportedMessage struct {
	ID        int       `json:"id"`
	Date      time.Time `json:"date"`
	Text      string    `json:"text"`
	MediaType string    `json:"media_type,omitempty"`
	FileName  string    `json:"file_name,omitempty"`
	FileSize  int64     `json:"file_size,omitempty"`
}

func exportOne(msg *tg.Message) ExportedMessage {
	exported := ExportedMessage{
		ID:   msg.ID,
		Date: time.Unix(int64(msg.Date), 0).UTC(),
		Text: msg.Message,
	}
	switch media := msg.Media.(type) {
	case *tg.MessageMediaDocument:
		if media.Document == nil { // expired / self-destructed
			break
		}
		if doc, ok := media.Document.AsNotEmpty(); ok {
			exported.MediaType = "document"
			exported.FileSize = doc.Size
			for _, attr := range doc.Attributes {
				if fn, ok := attr.(*tg.DocumentAttributeFilename); ok {
					exported.FileName = fn.FileName
				}
			}
		}
	case *tg.MessageMediaPhoto:
		exported.MediaType = "photo"
	}
	return exported
}

// ExportChat exports messages from a channel to a JSON file. If the export
// is interrupted (Ctrl-C, network error) everything collected so far is
// still written, and the error is returned afterwards.
func ExportChat(ctx context.Context, api *tg.Client, targetChannel *tg.InputChannel, outputDir string, limit int) error {
	if err := os.MkdirAll(outputDir, 0o755); err != nil {
		return err
	}
	peer := &tg.InputPeerChannel{ChannelID: targetChannel.ChannelID, AccessHash: targetChannel.AccessHash}
	fileName := filepath.Join(outputDir, fmt.Sprintf("export_%d_%s.json", targetChannel.ChannelID, time.Now().Format("20060102_150405")))

	messages := []ExportedMessage{}
	offsetID := 0
	var fetchErr error

	fmt.Printf("📤 Exporting messages...\n")

	for limit <= 0 || len(messages) < limit {
		if err := ctx.Err(); err != nil {
			fetchErr = err
			break
		}
		reqLimit := 100
		if limit > 0 && limit-len(messages) < reqLimit {
			reqLimit = limit - len(messages)
		}

		res, err := api.MessagesGetHistory(ctx, &tg.MessagesGetHistoryRequest{Peer: peer, OffsetID: offsetID, Limit: reqLimit})
		if err != nil {
			if telegram.HandleFloodWaitCtx(ctx, err) {
				continue
			}
			fetchErr = fmt.Errorf("error fetching messages: %w", err)
			break
		}

		list, _ := telegram.ExtractMessages(res)
		// Next page = lowest ID of the whole page, so service-only pages
		// cannot end the export early.
		next := telegram.LowestMessageID(list)
		if next == 0 {
			break
		}
		for _, mc := range list {
			if msg, ok := mc.(*tg.Message); ok {
				messages = append(messages, exportOne(msg))
			}
		}
		fmt.Printf("\r📥 Exported %d messages...", len(messages))
		offsetID = next
		time.Sleep(200 * time.Millisecond)
	}

	// Write to a temp file first so a failed write never leaves a broken export.
	tmp := fileName + ".tmp"
	f, err := os.Create(tmp)
	if err != nil {
		return fmt.Errorf("cannot create export file: %w", err)
	}
	enc := json.NewEncoder(f)
	enc.SetIndent("", "  ")
	encErr := enc.Encode(messages)
	closeErr := f.Close()
	if encErr != nil || closeErr != nil {
		_ = os.Remove(tmp)
		if encErr == nil {
			encErr = closeErr
		}
		return fmt.Errorf("failed to write JSON: %w", encErr)
	}
	if err := os.Rename(tmp, fileName); err != nil {
		return err
	}

	fmt.Printf("\n✅ Exported %d messages to %s\n", len(messages), fileName)
	return fetchErr
}
