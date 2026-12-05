package main

import (
	"io"
	"log"
	"net"
	"os"
	"time"
)

func main() {
	if len(os.Args) != 4 {
		log.Fatal("usage: blackhole_proxy LISTEN TARGET BLOCK_FILE")
	}
	listener, err := net.Listen("tcp", os.Args[1])
	if err != nil {
		log.Fatal(err)
	}
	log.Printf("listening on %s and forwarding to %s", os.Args[1], os.Args[2])
	for {
		client, err := listener.Accept()
		if err != nil {
			log.Fatal(err)
		}
		server, err := net.DialTimeout("tcp", os.Args[2], 3*time.Second)
		if err != nil {
			_ = client.Close()
			continue
		}
		go pump(client, server, os.Args[3])
		go pump(server, client, os.Args[3])
	}
}

func pump(dst, src net.Conn, blockFile string) {
	defer dst.Close()
	defer src.Close()
	buffer := make([]byte, 32*1024)
	for {
		if blocked(blockFile) {
			time.Sleep(50 * time.Millisecond)
			continue
		}
		_ = src.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
		n, err := src.Read(buffer)
		if n > 0 && !blocked(blockFile) {
			if _, writeErr := dst.Write(buffer[:n]); writeErr != nil {
				return
			}
		}
		if err != nil {
			if netErr, ok := err.(net.Error); ok && netErr.Timeout() {
				continue
			}
			if err != io.EOF {
				log.Printf("forwarding ended: %v", err)
			}
			return
		}
	}
}

func blocked(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}
