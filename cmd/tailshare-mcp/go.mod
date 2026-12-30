module github.com/bropines/tailshare/cmd/tailshare-mcp

go 1.27.5

require (
	github.com/bropines/tailshare v0.0.0
	github.com/bropines/tailshare/transport/local v0.0.0
	golang.org/x/sys v0.32.0
)

require github.com/Microsoft/go-winio v0.6.2 // indirect

replace github.com/bropines/tailshare => ../..

replace github.com/bropines/tailshare/transport/local => ../../transport/local
