// Serves the folder $1 at up to 2 MB/s per file and writes its address to $2.
package main

import (
	"log"
	"net"
	"net/http"
	"os"
	"time"
)

type slow struct{ http.ResponseWriter }

func (s slow) Write(b []byte) (int, error) {
	time.Sleep(time.Duration(len(b)) * time.Second / 2_000_000)
	return s.ResponseWriter.Write(b)
}

func main() {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		log.Fatal(err)
	}
	if err := os.WriteFile(os.Args[2], []byte("http://"+l.Addr().String()), 0o600); err != nil {
		log.Fatal(err)
	}
	files := http.FileServer(http.Dir(os.Args[1]))
	log.Fatal(http.Serve(l, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		log.Println(r.URL.Path, r.Header.Get("Range"))
		files.ServeHTTP(slow{w}, r)
	})))
}
