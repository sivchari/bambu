//go:build linux && (386 || amd64 || arm)

package discovery

// SO_REUSEPORT, which package syscall lacks for these architectures.
const soReusePort = 0xf
