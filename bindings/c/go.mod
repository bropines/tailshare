module github.com/bropines/tailshare/bindings/c

go 1.27.5

require (
	github.com/bropines/tailshare v0.3.7
	github.com/bropines/tailshare/transport/local v0.0.0
	github.com/bropines/tailshare/transport/quic v0.0.0
)

require (
	github.com/Microsoft/go-winio v0.6.2 // indirect
	github.com/quic-go/quic-go v0.64.0 // indirect
	golang.org/x/crypto v0.54.0 // indirect
	golang.org/x/net v0.56.0 // indirect
	golang.org/x/sys v0.47.0 // indirect
)

replace github.com/bropines/tailshare => ../..

replace github.com/bropines/tailshare/transport/local => ../../transport/local

replace github.com/bropines/tailshare/transport/quic => ../../transport/quic
