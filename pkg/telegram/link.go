package telegram

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/gotd/td/tg"

	"tg-dlp/pkg/runtime"
)

// LinkInfo is a parsed Telegram link.
type LinkInfo struct {
	ChannelID     int64
	AccessHash    int64
	Username      string
	MessageID     int
	ThreadID      int // from ?thread=
	TopicID       int // from t.me/<chat>/<topic>/<message>
	IsUsername    bool
	IsChannelOnly bool
}

// Path segments of t.me that are not channel usernames.
var reservedPaths = map[string]string{
	"joinchat":    "invite links are not supported - join the chat first, then use its normal link",
	"addstickers": "sticker links are not supported",
	"addemoji":    "emoji pack links are not supported",
	"share":       "share links are not supported",
	"proxy":       "proxy links are not supported",
	"socks":       "proxy links are not supported",
	"boost":       "boost links are not supported",
	"addlist":     "folder links are not supported",
	"login":       "login links are not supported",
}

// ParseLink parses public and private Telegram links:
//
//	t.me/name            t.me/name/123           t.me/name/<topic>/123
//	t.me/c/ID            t.me/c/ID/123           t.me/c/ID/<topic>/123
//	...?thread=456       t.me/s/name/123 (web preview)
func ParseLink(link string) (*LinkInfo, error) {
	link = strings.TrimSpace(link)
	info := &LinkInfo{}

	if idx := strings.IndexAny(link, "?#"); idx != -1 {
		query := link[idx+1:]
		link = link[:idx]
		for _, param := range strings.Split(query, "&") {
			if v, ok := strings.CutPrefix(param, "thread="); ok {
				if id, err := strconv.Atoi(v); err == nil {
					info.ThreadID = id
				}
			}
		}
	}

	path := link
	lower := strings.ToLower(link)
	for _, host := range []string{"t.me/", "telegram.me/", "telegram.dog/"} {
		if i := strings.Index(lower, host); i >= 0 {
			path = link[i+len(host):]
			break
		}
	}
	path = strings.TrimPrefix(path, "@")

	var segs []string
	for _, s := range strings.Split(path, "/") {
		if s != "" {
			segs = append(segs, s)
		}
	}
	if len(segs) > 1 && segs[0] == "s" {
		segs = segs[1:]
	}
	if len(segs) == 0 {
		return nil, fmt.Errorf("invalid link format")
	}

	// numeric tail: [message] or [topic, message]
	setTail := func(rest []string) error {
		switch len(rest) {
		case 0:
			info.IsChannelOnly = true
		case 1:
			id, err := strconv.Atoi(rest[0])
			if err != nil {
				return fmt.Errorf("cannot parse message ID: %w", err)
			}
			info.MessageID = id
		case 2:
			topic, err1 := strconv.Atoi(rest[0])
			id, err2 := strconv.Atoi(rest[1])
			if err1 != nil || err2 != nil {
				return fmt.Errorf("cannot parse topic/message ID")
			}
			info.TopicID, info.MessageID = topic, id
		default:
			return fmt.Errorf("invalid link format")
		}
		return nil
	}

	if segs[0] == "c" {
		if len(segs) < 2 {
			return nil, fmt.Errorf("invalid link format")
		}
		channelID, err := strconv.ParseInt(segs[1], 10, 64)
		if err != nil {
			return nil, fmt.Errorf("cannot parse channel ID: %w", err)
		}
		info.ChannelID = NormalizeChannelID(channelID)
		if err := setTail(segs[2:]); err != nil {
			return nil, err
		}
		return info, nil
	}

	name := segs[0]
	if strings.HasPrefix(name, "+") {
		return nil, fmt.Errorf("invite links are not supported - join the chat first, then use its normal link")
	}
	if msg, bad := reservedPaths[strings.ToLower(name)]; bad {
		return nil, fmt.Errorf("%s", msg)
	}
	info.Username = name
	info.IsUsername = true
	if err := setTail(segs[1:]); err != nil {
		return nil, err
	}
	return info, nil
}

// ResolveUsername resolves @username to an InputChannel.
func ResolveUsername(ctx context.Context, api *tg.Client, username string) (*tg.InputChannel, error) {
	runtime.DebugLog("Calling ContactsResolveUsername: %s", username)
	res, err := api.ContactsResolveUsername(ctx, &tg.ContactsResolveUsernameRequest{Username: username})
	if err != nil {
		return nil, fmt.Errorf("cannot find username '%s': %w", username, err)
	}

	for _, chat := range res.Chats {
		if c, ok := chat.(*tg.Channel); ok {
			runtime.DebugLog("Channel found - ID: %d, AccessHash: %d", c.ID, c.AccessHash)
			return &tg.InputChannel{ChannelID: c.ID, AccessHash: c.AccessHash}, nil
		}
	}
	return nil, fmt.Errorf("username '%s' is not a channel", username)
}

// ResolveInputPeer resolves @username to any kind of peer (user, bot,
// group or channel). Useful for uploads to users and bots.
func ResolveInputPeer(ctx context.Context, api *tg.Client, username string) (tg.InputPeerClass, error) {
	res, err := api.ContactsResolveUsername(ctx, &tg.ContactsResolveUsernameRequest{Username: username})
	if err != nil {
		return nil, fmt.Errorf("cannot find username '%s': %w", username, err)
	}
	switch p := res.Peer.(type) {
	case *tg.PeerUser:
		for _, u := range res.Users {
			if user, ok := u.(*tg.User); ok && user.ID == p.UserID {
				return &tg.InputPeerUser{UserID: user.ID, AccessHash: user.AccessHash}, nil
			}
		}
	case *tg.PeerChannel:
		for _, c := range res.Chats {
			if ch, ok := c.(*tg.Channel); ok && ch.ID == p.ChannelID {
				return &tg.InputPeerChannel{ChannelID: ch.ID, AccessHash: ch.AccessHash}, nil
			}
		}
	case *tg.PeerChat:
		return &tg.InputPeerChat{ChatID: p.ChatID}, nil
	}
	return nil, fmt.Errorf("cannot resolve '%s'", username)
}

// JoinChannel joins a channel, ignoring already-participant errors.
func JoinChannel(ctx context.Context, api *tg.Client, inputChannel *tg.InputChannel) error {
	runtime.DebugLog("Calling ChannelsJoinChannel...")
	_, err := api.ChannelsJoinChannel(ctx, inputChannel)
	if err != nil {
		if strings.Contains(err.Error(), "USER_ALREADY_PARTICIPANT") {
			runtime.DebugLog("Already a participant in this channel.")
			return nil
		}
		return err
	}
	runtime.DebugLog("Successfully joined the channel.")
	return nil
}

// FetchChannelByID resolves a channel ID to an InputChannel by querying the server.
func FetchChannelByID(ctx context.Context, api *tg.Client, channelID int64) (*tg.InputChannel, error) {
	channelsRes, err := api.ChannelsGetChannels(ctx, []tg.InputChannelClass{
		&tg.InputChannel{ChannelID: channelID, AccessHash: 0},
	})
	if err != nil {
		return nil, err
	}
	var chats []tg.ChatClass
	switch chs := channelsRes.(type) {
	case *tg.MessagesChats:
		chats = chs.Chats
	case *tg.MessagesChatsSlice:
		chats = chs.Chats
	}
	for _, chat := range chats {
		if c, ok := chat.(*tg.Channel); ok && c.ID == channelID {
			return &tg.InputChannel{ChannelID: c.ID, AccessHash: c.AccessHash}, nil
		}
	}
	return nil, fmt.Errorf("channel %d not found", channelID)
}
