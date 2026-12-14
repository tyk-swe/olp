package sandbox

import (
	"errors"
	"net"
	"os"
	"os/exec"
	"runtime"
)

func RunHost() error {
	if runtime.GOOS != "linux" {
		return errors.New("provider sandbox requires Linux")
	}
	info, err := os.Stat(socket)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSocket == 0 {
		return errors.New("missing sandbox proxy")
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return err
	}
	defer func() { _ = listener.Close() }()
	go serve(listener, func(client net.Conn) {
		upstream, err := net.Dial("unix", socket)
		if err != nil {
			return
		}
		defer func() { _ = upstream.Close() }()
		bridge(client, client, upstream)
	})
	proxy := "http://" + listener.Addr().String()
	cmd := exec.Command("/bin/bun", "--no-install", "--no-env-file", "/runtime/host.js")
	cmd.Env = []string{"HOME=" + sandboxHome, "PATH=/bin", "LANG=C.UTF-8", "HTTP_PROXY=" + proxy, "HTTPS_PROXY=" + proxy, "http_proxy=" + proxy, "https_proxy=" + proxy}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	return cmd.Run()
}
