package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"syscall"
	"time"
)

func main() {
	once := flag.Bool("once", false, "jalankan satu putaran ingest lalu keluar")
	every := flag.Duration("every", 10*time.Minute, "interval ingest")
	scores := flag.Bool("scores", false, "cetak skor sentimen per ticker lalu keluar")
	reportNow := flag.Bool("report-now", false, "kirim satu laporan uji ke Telegram lalu keluar (tidak menandai report_log)")
	evalDays := flag.Int("eval", 0, "cetak evaluasi sinyal N hari terakhir lalu keluar")
	apiAddr := flag.String("api", "", "jalankan API baca-saja untuk dashboard di alamat ini (mis. :8080), tanpa ingest")
	hashPw := flag.Bool("hash-password", false, "baca satu baris kata sandi dari stdin, cetak hash untuk SE_API_PASS_HASH, lalu keluar")
	flag.Parse()

	if *hashPw {
		if err := runHashPassword(); err != nil {
			log.Fatalf("hash: %v", err)
		}
		return
	}

	dsn := os.Getenv("POSTGRES_URL")
	if dsn == "" {
		log.Fatal("POSTGRES_URL belum diset")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	st, err := NewStore(ctx, dsn)
	if err != nil {
		log.Fatalf("db: %v", err)
	}
	defer st.Close()
	if *apiAddr != "" {
		// mode API murni baca: tidak menjalankan DDL (migrasi tetap dilakukan engine utama)
	} else if err := st.Migrate(ctx); err != nil {
		log.Fatalf("migrate: %v", err)
	}
	m, err := loadMatcher()
	if err != nil {
		log.Fatalf("tickers: %v", err)
	}

	if *apiAddr != "" {
		if err := RunAPI(ctx, st, *apiAddr); err != nil {
			log.Fatalf("api: %v", err)
		}
		return
	}

	if *evalDays > 0 {
		out, err := RunEval(ctx, st, *evalDays)
		if err != nil {
			log.Fatalf("evaluasi: %v", err)
		}
		fmt.Print(out)
		return
	}

	if *scores {
		if err := PrintScores(ctx, st, splitCSV(getenv("SE_LLM_MODELS", "ag/gemini-3.8-flash-low"))); err != nil {
			log.Fatalf("skor: %v", err)
		}
		return
	}

	if n, err := st.Rematch(ctx, m); err != nil {
		log.Printf("[warn] rematch: %v", err)
	} else if n > 0 {
		log.Printf("rematch: %d pasangan berita-ticker baru dari berita tersimpan", n)
	}

	var llm *LLMClient
	models := splitCSV(getenv("SE_LLM_MODELS", "ag/gemini-3.8-flash-low"))
	maxPerRun := envInt("SE_LLM_MAX_PER_RUN", 30)
	if key := os.Getenv("SE_LLM_API_KEY"); key != "" && os.Getenv("SE_LLM_BASE_URL") != "" {
		llm = NewLLM(os.Getenv("SE_LLM_BASE_URL"), key)
		log.Printf("llm aktif: model=%v maks/putaran=%d prompt=%s", models, maxPerRun, promptVersion)
	} else {
		log.Print("llm nonaktif: SE_LLM_API_KEY / SE_LLM_BASE_URL belum diset")
	}
	if *reportNow {
		tg, err := NewTG(os.Getenv("SE_TELEGRAM_TOKEN"), os.Getenv("SE_TELEGRAM_CHAT_ID"))
		if err != nil {
			log.Fatalf("telegram: %v", err)
		}
		b := NewBot(tg, st, m, models, getenv("SE_MODE", "log-only"))
		if _, err := tg.Send(ctx, "🧪 Uji coba pengiriman laporan (bukan laporan terjadwal). Tombol di bawah boleh ditekan untuk tes.", nil); err != nil {
			log.Fatalf("kirim: %v", err)
		}
		if err := b.SendReport(ctx, time.Now()); err != nil {
			log.Fatalf("laporan: %v", err)
		}
		return
	}

	var bot *Bot
	if tok, chat := os.Getenv("SE_TELEGRAM_TOKEN"), os.Getenv("SE_TELEGRAM_CHAT_ID"); tok != "" && chat != "" && !*once {
		tg, err := NewTG(tok, chat)
		if err != nil {
			log.Printf("[warn] bot nonaktif: %v", err)
		} else {
			bot = NewBot(tg, st, m, models, getenv("SE_MODE", "log-only"))
			log.Printf("bot aktif: laporan pagi 08.00 WIB (hari kerja), model utama=%s", bot.primary)
		}
	} else if !*once {
		log.Print("bot nonaktif: SE_TELEGRAM_TOKEN / SE_TELEGRAM_CHAT_ID belum diset")
	}
	round := func() {
		IngestOnce(ctx, st, m)
		MaybeFetchPrices(ctx, st, m)
		if llm != nil {
			AnalyzeOnce(ctx, st, llm, models, maxPerRun)
		}
		MaybeSignals(ctx, st, models, getenv("SE_MODE", "log-only"), llm != nil)
		if n, err := st.FillOutcomes(ctx); err != nil {
			log.Printf("[warn] hasil sinyal: %v", err)
		} else if n > 0 {
			log.Printf("hasil sinyal: %d kolom return terisi", n)
		}
	}

	round() // selalu satu putaran saat start (kejar jadwal yang terlewat)
	if *once {
		return
	}
	if bot != nil {
		go bot.Run(ctx)
		go bot.ReportLoop(ctx)
	}
	t := time.NewTicker(*every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			log.Print("berhenti")
			return
		case <-t.C:
			round()
		}
	}
}
