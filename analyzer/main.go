// Analyzer: each running pod acts as one lab instrument. It pulls samples off the
// work queue, "runs" the requested assay, and records results in the LIMS database.
package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"math/rand"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	_ "github.com/lib/pq"
	"github.com/redis/go-redis/v9"
)

type job struct {
	ID         int    `json:"id"`
	SampleCode string `json:"sample_code"`
	Assay      string `json:"assay"`
}

type analyte struct {
	Name      string
	Unit      string
	Low, High float64 // reference range
}

type reading struct {
	Analyte string  `json:"analyte"`
	Value   float64 `json:"value"`
	Unit    string  `json:"unit"`
	RefLow  float64 `json:"ref_low"`
	RefHigh float64 `json:"ref_high"`
	Flag    string  `json:"flag,omitempty"` // "H" or "L" when outside the reference range
}

var panels = map[string][]analyte{
	"ph":           {{"pH", "", 6.5, 8.5}},
	"conductivity": {{"Conductivity", "µS/cm", 50, 1500}},
	"heavy_metals": {{"Lead (Pb)", "µg/L", 0, 10}, {"Cadmium (Cd)", "µg/L", 0, 3}, {"Arsenic (As)", "µg/L", 0, 10}},
	"glucose":      {{"Glucose", "mg/dL", 70, 140}},
}

func env(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func main() {
	instrument, _ := os.Hostname() // pod name in Kubernetes
	queue := env("QUEUE_NAME", "assay-queue")

	db, err := sql.Open("postgres", fmt.Sprintf(
		"host=%s dbname=%s user=%s password=%s sslmode=disable connect_timeout=3",
		env("DB_HOST", "postgres"), env("DB_NAME", "lab"), env("DB_USER", "lab"), env("DB_PASSWORD", "lab")))
	if err != nil {
		log.Fatal(err)
	}
	rdb := redis.NewClient(&redis.Options{Addr: env("REDIS_HOST", "redis") + ":6379"})

	// Kubernetes sends SIGTERM before killing a pod (scale-down, rolling update, node drain).
	// We stop taking new samples but let the one in progress finish.
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()

	go func() {
		http.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte("ok")) })
		log.Fatal(http.ListenAndServe(":8080", nil))
	}()

	log.Printf("instrument %s online, waiting for samples on %q", instrument, queue)
	for ctx.Err() == nil {
		res, err := rdb.BRPop(ctx, 5*time.Second, queue).Result()
		if errors.Is(err, redis.Nil) {
			continue // queue empty, poll again
		}
		if err != nil {
			if ctx.Err() != nil {
				break
			}
			log.Printf("redis: %v (retrying)", err)
			time.Sleep(2 * time.Second)
			continue
		}
		var j job
		if err := json.Unmarshal([]byte(res[1]), &j); err != nil {
			log.Printf("discarding malformed job %q: %v", res[1], err)
			continue
		}
		process(db, instrument, j)
	}
	log.Printf("instrument %s received shutdown signal, going offline", instrument)
}

func process(db *sql.DB, instrument string, j job) {
	if _, err := db.Exec(`UPDATE samples SET status = 'running', analyzer = $1 WHERE id = $2`, instrument, j.ID); err != nil {
		log.Printf("%s: db error, sample lost: %v", j.SampleCode, err)
		return
	}

	time.Sleep(time.Duration(2000+rand.Intn(4000)) * time.Millisecond) // instrument run time

	status, result := "completed", any(measure(j.Assay))
	if rand.Float64() < 0.05 {
		status, result = "qc_failed", map[string]string{"error": "QC control out of range, rerun required"}
	}
	body, _ := json.Marshal(result)
	if _, err := db.Exec(`UPDATE samples SET status = $1, result = $2, completed_at = now() WHERE id = $3`,
		status, string(body), j.ID); err != nil {
		log.Printf("%s: db error saving result: %v", j.SampleCode, err)
		return
	}
	log.Printf("%s %-12s -> %s", j.SampleCode, j.Assay, status)
}

func measure(assay string) []reading {
	out := []reading{}
	for _, a := range panels[assay] {
		span := a.High - a.Low
		// Mostly in range, with some lows and highs so flags show up.
		v := a.Low - 0.15*span + rand.Float64()*1.4*span
		v = math.Max(0, math.Round(v*100)/100)
		r := reading{Analyte: a.Name, Value: v, Unit: a.Unit, RefLow: a.Low, RefHigh: a.High}
		if v > a.High {
			r.Flag = "H"
		} else if v < a.Low {
			r.Flag = "L"
		}
		out = append(out, r)
	}
	return out
}
