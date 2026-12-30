// Run with go run ./examples/ipc. No network listener or file access.
package main

import (
	"bufio"
	"context"
	"fmt"
	"log"
	"net"
	"time"

	ts "github.com/bropines/tailshare"
	"github.com/bropines/tailshare/ipc"
)

func main() {
	var jobs ipc.Jobs
	var diag ipc.Diagnostics
	var budget ts.ResourceBudget
	const handle = "demo01" // the host supplies an opaque local job handle
	if err := jobs.Set(ipc.Job{Handle: handle, State: "running", Total: 1024}); err != nil {
		log.Fatal(err)
	}

	cfg := ipc.Config{Jobs: &jobs, Diagnostics: &diag, Resources: &budget}
	// In an application pass the same callback to ts.Config.Event and enable
	// ts.Config.Diagnostics. The host chooses which jobs the client can see.
	progress := func(ev ts.Event) {
		jobs.Observe(handle, ev)
		diag.Observe(handle, ev)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	client, server := net.Pipe()
	done := make(chan error, 1)
	go func() { done <- ipc.Serve(ctx, server, cfg) }()
	in := bufio.NewReader(client)
	send := func(line string) {
		if _, err := fmt.Fprintln(client, line); err != nil {
			log.Fatal(err)
		}
	}
	read := func() {
		line, err := in.ReadString('\n')
		if err != nil {
			log.Fatal(err)
		}
		fmt.Print(line)
	}
	send(`{"v":1,"id":1,"method":"jobs.snapshot"}`)
	read()
	send(`{"v":1,"id":2,"method":"jobs.watch","revision":1}`)
	progress(ts.Event{Type: "progress", Outgoing: true, Done: 768, Total: 1024,
		Diagnostics: &ts.TransferDiagnostics{Hash: time.Millisecond, Write: 8 * time.Millisecond}})
	read()
	send(`{"v":1,"id":3,"method":"diagnostics","handle":"demo01"}`)
	read()
	// Only the host's confirmed result can mark a delivery complete.
	if err := jobs.Set(ipc.Job{Handle: handle, State: "delivered", Done: 1024, Total: 1024}); err != nil {
		log.Fatal(err)
	}
	send(`{"v":1,"id":4,"method":"job.get","handle":"demo01"}`)
	read()
	client.Close()
	if err := <-done; err != nil {
		log.Fatal(err)
	}
}
