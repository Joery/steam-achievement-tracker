package main

import (
	"context"
	"flag"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"
	_ "time/tzdata"
)

var version = "1.0.0-beta.5"
var releaseChannel string

func main() {
	if len(os.Args) > 1 && os.Args[1] == "--container" {
		log.Fatal(startContainer(os.Args[2:]))
	}
	dir := flag.String("data", "./data", "Persistent data directory")
	listen := flag.String("listen", ":8080", "HTTP listen address")
	flag.Parse()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	a, e := newApp(ctx, *dir, newSteamClient())
	if e != nil {
		log.Fatal(e)
	}
	srv := &http.Server{Addr: *listen, Handler: a.router(), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 30 * time.Second, WriteTimeout: 120 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 1 << 20}
	a.background(a.schedule)
	a.background(a.updateSchedule)
	stopped := make(chan error, 1)
	log.Printf("Steam Achievement Tracker (SAT) v%s listening on %s", version, *listen)
	go func() { stopped <- srv.ListenAndServe() }()
	select {
	case e = <-stopped:
		stop()
	case <-ctx.Done():
	}
	shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := a.shutdown(shutdown, srv); err != nil {
		log.Print("Shutdown incomplete: ", err)
	}
	if e != nil && e != http.ErrServerClosed {
		log.Fatal(e)
	}
}
