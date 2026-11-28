package cmd

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"

	"github.com/gotd/td/tg"

	"tg-dlp/core/client"
	"tg-dlp/core/dcpool"
	"tg-dlp/core/downloader"
	"tg-dlp/core/middlewares"
	"tg-dlp/pkg/runtime"
	tgtg "tg-dlp/pkg/telegram"
)

// parseSize parses rates like "500K", "1.5M", "2MB", "1024" into bytes/second.
// An invalid value is an error (the old code silently meant "unlimited").
func parseSize(s string) (int64, error) {
	orig := s
	s = strings.ToUpper(strings.TrimSpace(s))
	if s == "" {
		return 0, nil
	}
	s = strings.TrimSuffix(s, "B")
	mult := 1.0
	switch {
	case strings.HasSuffix(s, "K"):
		mult, s = 1024, strings.TrimSuffix(s, "K")
	case strings.HasSuffix(s, "M"):
		mult, s = 1024*1024, strings.TrimSuffix(s, "M")
	case strings.HasSuffix(s, "G"):
		mult, s = 1024*1024*1024, strings.TrimSuffix(s, "G")
	}
	v, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil || v < 0 {
		return 0, fmt.Errorf("invalid --limit-rate %q (examples: 500K, 1.5M, 2MB)", orig)
	}
	return int64(v * mult), nil
}

// RunDownloadCmd implements the "download"/"dl" command.
func RunDownloadCmd(args []string, appID int, appHash, sessionPath string) error {
	dlCmd := flag.NewFlagSet("download", flag.ExitOnError)
	dlCmd.Usage = func() {
		fmt.Print(`
Usage: tg-dlp download [options] [links...]

Options:
  -u, --url string       Telegram link (Message or Channel). Can be repeated
  -d, --dir string       Output directory (Default: "downloads")
  -i, --filter string    Filter file types (e.g., mp4,mkv,mp3)
  -t, --template string  Filename template: {id} {ext} {name} (e.g., "{id}_{name}")
  -c, --concurrency int  Max threads per file (Default: 4; small files use fewer)
  -l, --limit int        Max files downloaded at once in bulk mode (Default: 2)
  --pool int             DC connection pool size per data center (Default: 8)
  --reconnect-timeout d  How long to wait for a lost connection (Default: 5m, 0 = forever)
  -r, --limit-rate string Total download speed limit (e.g., 500K, 1.5M)
  --takeout              Use Takeout Session to reduce rate limits
  --auto-join            Automatically join private channels
  --skip-same            Skip downloading if file already exists
  --overwrite            Overwrite existing files
  --skip-flood           Do not wait on FLOOD_WAIT (skip the item instead)
                         (without it every worker waits out its own FLOOD_WAIT)
  --dry-run              List what would be downloaded without downloading
  -p, --percent          Bulk download: show only the files being downloaded now
                         and the total percentage (no Downloaded/Skipped lines)
                         (long form: --show-percentage-only)
  --proxy string         Manual proxy URL (socks5://, http://)
  --no-proxy             Do not use system proxy
  -debug, --debug        Show detailed logs (also: --verbose)
`)
	}

	autoJoinPtr := dlCmd.Bool("auto-join", false, "Automatically join channels")
	debugPtr := dlCmd.Bool("debug", false, "Show detailed logs")
	verbosePtr := dlCmd.Bool("verbose", false, "Show detailed logs")
	takeoutPtr := dlCmd.Bool("takeout", false, "Use Takeout Session to reduce rate limits")
	skipSamePtr := dlCmd.Bool("skip-same", false, "Skip downloading if file already exists")
	overwritePtr := dlCmd.Bool("overwrite", false, "Overwrite existing files")
	skipFloodPtr := dlCmd.Bool("skip-flood", false, "Do not wait on FLOOD_WAIT")
	dryRunPtr := dlCmd.Bool("dry-run", false, "List what would be downloaded without downloading")
	percentOnlyPtr := dlCmd.Bool("percent", false, "Bulk: show only current downloads and total percentage")
	dlCmd.BoolVar(percentOnlyPtr, "p", false, "Bulk: show only current downloads and total percentage (shorthand)")
	dlCmd.BoolVar(percentOnlyPtr, "show-percentage-only", false, "Bulk: show only current downloads and total percentage")
	proxyPtr := dlCmd.String("proxy", "", "Manual proxy URL")
	noProxyPtr := dlCmd.Bool("no-proxy", false, "Do not use system proxy")

	concurrencyPtr := dlCmd.Int("concurrency", downloader.DefaultThreads, "Max threads per file")
	dlCmd.IntVar(concurrencyPtr, "c", downloader.DefaultThreads, "Max threads per file")
	tasksPtr := dlCmd.Int("limit", downloader.DefaultTasks, "Max files downloaded at once")
	dlCmd.IntVar(tasksPtr, "l", downloader.DefaultTasks, "Max files downloaded at once")
	poolPtr := dlCmd.Int("pool", dcpool.DefaultSize, "DC connection pool size (0 = unlimited)")
	reconnectPtr := dlCmd.Duration("reconnect-timeout", middlewares.DefaultReconnectTimeout, "Wait for a lost connection (0 = forever)")

	limitRatePtr := dlCmd.String("limit-rate", "", "Total download speed limit (e.g., 500K, 1.5M)")
	dlCmd.StringVar(limitRatePtr, "r", "", "Download speed limit (shorthand)")

	templatePtr := dlCmd.String("t", "", "Filename template")
	dlCmd.StringVar(templatePtr, "template", "", "Filename template")

	var links StringSlice
	dlCmd.Var(&links, "u", "Links to download")
	dlCmd.Var(&links, "url", "Links to download")

	outDirPtr := dlCmd.String("d", "downloads", "Output directory")
	dlCmd.StringVar(outDirPtr, "dir", "downloads", "Output directory")

	filterPtr := dlCmd.String("i", "", "File types to download")
	dlCmd.StringVar(filterPtr, "filter", "", "File types to download")

	_ = dlCmd.Parse(args) // flag.ExitOnError: never returns an error

	// Links may also be given as plain arguments: tg-dlp dl https://t.me/x/1
	links = append(links, dlCmd.Args()...)

	if *debugPtr || *verbosePtr {
		runtime.DebugMode = true
	}
	runtime.SkipFlood = *skipFloodPtr

	if *overwritePtr && *skipSamePtr {
		return errors.New("--overwrite and --skip-same cannot be used together")
	}
	if len(links) == 0 {
		fmt.Println("❌ No links provided. Use -u <link> to download.")
		dlCmd.Usage()
		return nil
	}

	if *concurrencyPtr < 0 || *tasksPtr < 0 {
		return errors.New("--concurrency and --limit must be positive numbers (0 = default)")
	}
	if *poolPtr < 0 {
		return errors.New("--pool must be 0 (unlimited) or a positive number")
	}
	limitBytes, err := parseSize(*limitRatePtr)
	if err != nil {
		return err
	}

	job := downloader.Job{
		OutputDir:  *outDirPtr,
		FilterExts: filterSetToSlice(tgtg.ParseExtensions(*filterPtr)),
		SkipSame:   *skipSamePtr,
		Overwrite:  *overwritePtr,
		Template:   *templatePtr,

		PercentOnly: *percentOnlyPtr,
	}

	// Ctrl-C cancels the context: running downloads stop cleanly and keep
	// their .part files, so the next run resumes where this one stopped.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// tdl-style connection handling: recovery, retry and flood-wait
	// middlewares on the main client and on every DC pool connection.
	reconnect := *reconnectPtr
	client.SetTuning(client.Tuning{RootCtx: ctx, ReconnectTimeout: reconnect})

	cli, err := client.GetClient(appID, appHash, sessionPath, *noProxyPtr, *proxyPtr)
	if err != nil {
		return err
	}

	return cli.Run(ctx, func(ctx context.Context) error {
		if err := client.CheckAuth(ctx, cli); err != nil {
			return err
		}

		pool := dcpool.NewPool(cli, int64(*poolPtr), middlewares.Default(ctx, reconnect)...)
		defer func() { _ = pool.Close() }()

		if *takeoutPtr {
			fmt.Println("\n🔄 Takeout mode on. (Rate limit reduced; the session starts with the first download)")
		}

		dl := downloader.NewWithConfig(downloader.Options{
			Concurrency: *concurrencyPtr,
			Tasks:       *tasksPtr,
			LimitRate:   limitBytes,
			Pool:        pool,
			Takeout:     *takeoutPtr,
		})

		return runDownloadLoop(ctx, tg.NewClient(cli), links, job, *autoJoinPtr, *dryRunPtr, dl)
	})
}

func runDownloadLoop(ctx context.Context, api *tg.Client, links []string, job downloader.Job, autoJoin, dryRun bool, dl *downloader.Downloader) error {
	failures := 0

	for idx, link := range links {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		fmt.Printf("\n--- [%d/%d] %s ---\n", idx+1, len(links), link)

		linkInfo, err := tgtg.ParseLink(link)
		if err != nil {
			fmt.Printf("❌ Failed to parse link: %v\n", err)
			failures++
			continue
		}

		var targetChannel *tg.InputChannel
		if linkInfo.IsUsername {
			fmt.Printf("🔍 Resolving username '%s'...\n", linkInfo.Username)
			targetChannel, err = tgtg.ResolveUsername(ctx, api, linkInfo.Username)
			if err != nil {
				fmt.Printf("❌ Error: %v\n", err)
				failures++
				continue
			}
		} else {
			targetChannel, err = tgtg.FetchChannelByID(ctx, api, linkInfo.ChannelID)
			if err != nil {
				// Not in the local peer cache: try anyway, the server may still accept it.
				targetChannel = &tg.InputChannel{ChannelID: linkInfo.ChannelID, AccessHash: 0}
			}
		}

		if autoJoin {
			fmt.Println("🔗 Joining channel...")
			if err := tgtg.JoinChannel(ctx, api, targetChannel); err != nil {
				fmt.Printf("⚠ Could not join channel: %v\n", err)
			}
		}

		switch {
		case linkInfo.ThreadID > 0:
			if dryRun {
				fmt.Printf("🔍 [dry-run] Would download media from thread %d of channel %d\n", linkInfo.ThreadID, targetChannel.ChannelID)
				continue
			}
			if err := dl.ThreadMedia(ctx, api, targetChannel, linkInfo.ThreadID, job); err != nil {
				fmt.Printf("❌ Error: %v\n", err)
				failures++
			}

		case linkInfo.IsChannelOnly:
			if dryRun {
				fmt.Printf("🔍 [dry-run] Would download all media from channel %d\n", targetChannel.ChannelID)
				continue
			}
			if err := dl.ChannelMedia(ctx, api, targetChannel, job); err != nil {
				fmt.Printf("❌ Error: %v\n", err)
				failures++
			}

		default:
			res, err := api.ChannelsGetMessages(ctx, &tg.ChannelsGetMessagesRequest{
				Channel: targetChannel,
				ID:      []tg.InputMessageClass{&tg.InputMessageID{ID: linkInfo.MessageID}},
			})
			if err != nil {
				if strings.Contains(err.Error(), "CHANNEL_PRIVATE") || strings.Contains(err.Error(), "CHANNEL_INVALID") {
					fmt.Println("❌ You are not a member of this channel. Use '--auto-join' to join.")
				} else {
					fmt.Printf("❌ Error fetching post: %v\n", err)
				}
				failures++
				continue
			}
			var msg *tg.Message
			list, _ := tgtg.ExtractMessages(res)
			for _, mc := range list {
				if m, ok := mc.(*tg.Message); ok && m.ID == linkInfo.MessageID {
					msg = m
					break
				}
			}
			if msg == nil || msg.Media == nil {
				fmt.Println("❌ No media in this post.")
				failures++
				continue
			}
			if dryRun {
				fmt.Printf("🔍 [dry-run] Would download media from message %d of channel %d\n", linkInfo.MessageID, targetChannel.ChannelID)
				continue
			}
			if _, err := dl.SingleMedia(ctx, api, targetChannel, msg, job); err != nil {
				fmt.Printf("❌ Error: %v\n", err)
				failures++
			}
		}
	}

	if err := ctx.Err(); err != nil {
		return err
	}
	if failures > 0 {
		return fmt.Errorf("%d of %d link(s) had errors", failures, len(links))
	}
	fmt.Println("\n🎉 All tasks completed!")
	return nil
}
