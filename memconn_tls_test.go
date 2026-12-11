package memconn_test

import (
	"bytes"
	"context"
	"crypto/ed25519"
	cryptorand "crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/binary"
	"fmt"
	"io"
	"io/ioutil"
	"math/big"
	"math/rand"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/akutz/memconn"
)

func TestBufferedTLS(t *testing.T) {
	testParallelTLS(t, "memb")
}

func TestUnbufferedTLS(t *testing.T) {
	testParallelTLS(t, "memu")
}

func testParallelTLS(t *testing.T, network string) {

	rootCAs, hostKeyPair := testCertificates(t)

	// Announce a new listener named "localhost" the specified network.
	lis, err := memconn.Listen(network, "localhost")
	if err != nil {
		t.Fatalf(
			"failed to listen on network=%s laddr=%s: %v",
			network, "localhost", err)
	}

	// Ensure the listener is closed.
	defer lis.Close()

	// Start a goroutine that will wait for a client to dial the
	// listener and then echo back any data sent to the remote
	// connection.
	go func() {
		for {
			conn, err := lis.Accept()
			if err != nil {
				return
			}

			go func(conn net.Conn) {

				// Wrap the new connection inside of a TLS server.
				conn = tls.Server(conn, &tls.Config{
					Certificates: []tls.Certificate{hostKeyPair},
					RootCAs:      rootCAs,
				})

				// Ensure the connection is closed.
				defer func() {
					if network == "memu" {
						go io.Copy(ioutil.Discard, conn)
					}
					conn.Close()
				}()

				// Get the number of byes to read.
				var n int64
				binary.Read(conn, binary.LittleEndian, &n)

				// Echo the data by reading and writing n bytes from
				// and to the connection.
				if network == "memb" {
					io.CopyN(conn, conn, n)
				} else {
					io.CopyBuffer(conn, conn, make([]byte, n))
				}
			}(conn)
		}
	}()

	t.Run("Parallel", func(t *testing.T) {
		for i := 0; i < parallelTests; i++ {
			t.Run(fmt.Sprintf("%d", i), func(t *testing.T) {
				t.Parallel()

				// Dial the network named "localhost".
				conn, err := memconn.Dial(network, "localhost")
				if err != nil {
					t.Fatalf(
						"failed to dial network=%s laddr=%s: %v",
						network, "localhost", err)
				}

				// Wrap the connection in TLS. It's necessary to set the
				// "ServerName" field in the TLS configuration in order to
				// match one of the host certificate's Subject Alternate Name
				// values.
				conn = tls.Client(conn, &tls.Config{
					RootCAs:    rootCAs,
					ServerName: "localhost",
				})

				// Ensure the connection is closed.
				defer func() {
					if network == "memu" {
						go io.Copy(ioutil.Discard, conn)
					}
					conn.Close()
				}()

				// Get the number of bytes to write then read from
				// the connection.
				n := rand.Int63n(1023) + 1

				// Inform the remote side that n bytes will be sent.
				binary.Write(conn, binary.LittleEndian, n)

				// Create a buffer n bytes in length.
				data := make([]byte, n)

				// Fill the buffer with random data.
				rand.Read(data)

				// Write the data to the connection.
				io.CopyN(conn, bytes.NewReader(data), n)

				// Read the echoed data.
				buf := &bytes.Buffer{}
				io.CopyN(buf, conn, n)

				if data2 := buf.Bytes(); !bytes.Equal(data, data2) {
					t.Fatalf(
						"echo failed! len(data)=%d len(data2)=%d"+
							"\n\ndata=%v\n\ndata2=%v\n",
						len(data), len(data2), data, data2)
				}
			})
		}
	})
}

func TestTLS_HTTP_Memu(t *testing.T) {
	testTLS_HTTP(t, "memu", "localhost")
}

func TestTLS_HTTP_Memb(t *testing.T) {
	testTLS_HTTP(t, "memb", "localhost")
}

func testTLS_HTTP(t *testing.T, network, address string) {
	rootCAs, hostKeyPair := testCertificates(t)

	// Create a new listener.
	lis, err := memconn.Listen(network, address)
	if err != nil {
		t.Fatal(err)
	}

	// Wrap the listener in a TLS listener.
	lis = tls.NewListener(lis, &tls.Config{
		Certificates: []tls.Certificate{hostKeyPair},
		RootCAs:      rootCAs,
	})

	// Create a new HTTP mux and register a handler with it that responds
	// to requests with the text "Hello, world.".
	mux := http.NewServeMux()
	mux.Handle("/", http.HandlerFunc(
		func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprint(w, "Hello, world.")
		}))

	// Create a new HTTP server and specify its TLS config using the
	// already loaded key/pair and root CA pool.
	server := &http.Server{Handler: mux}
	defer server.Close()

	go func() {
		if err := server.Serve(lis); err != http.ErrServerClosed {
			t.Fatalf("http.Serve failed: %v", err)
		}
	}()

	// Create a new HTTP client that delegates its dialing to memconn.
	client := &http.Client{
		Transport: &http.Transport{
			DialContext: func(
				ctx context.Context, _, _ string) (net.Conn, error) {

				// Dial the server, but don't return it. It must be wrapped
				// in TLS.
				conn, err := memconn.DialContext(ctx, network, address)
				if err != nil {
					return nil, err
				}

				// Return a TLS-wrapped version of the dialed connection.
				return tls.Client(conn, &tls.Config{
					RootCAs:    rootCAs,
					ServerName: "localhost",
				}), nil
			},
		},
	}

	// Get the root resource and copy its response to os.Stdout. Please
	// note that the URL must contain a host name, even if it's ignored.
	rep, err := client.Get("http://localhost/")
	if err != nil {
		t.Fatal(err)
	}
	defer rep.Body.Close()

	buf, err := ioutil.ReadAll(rep.Body)
	if err != nil {
		t.Fatal(err)
	}

	sz := string(buf)
	if sz != "Hello, world." {
		t.Fatalf("invalid response: exp='%s' act='%s'", "Hello, world.", sz)
	}

	if err := server.Shutdown(context.Background()); err != nil {
		t.Fatalf("http.Shutdown failed: %v", err)
	}
}

func testCertificates(t *testing.T) (*x509.CertPool, tls.Certificate) {
	t.Helper()
	caPublic, caKey, err := ed25519.GenerateKey(cryptorand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	ca := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "MemConn test CA"},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.Add(24 * time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(cryptorand.Reader, ca, ca, caPublic, caKey)
	if err != nil {
		t.Fatal(err)
	}
	ca, err = x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(ca)
	hostPublic, hostKey, err := ed25519.GenerateKey(cryptorand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	host := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject:      pkix.Name{CommonName: "localhost"},
		DNSNames:     []string{"localhost"},
		NotBefore:    now.Add(-time.Hour),
		NotAfter:     now.Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err = x509.CreateCertificate(cryptorand.Reader, host, ca, hostPublic, caKey)
	if err != nil {
		t.Fatal(err)
	}
	return roots, tls.Certificate{Certificate: [][]byte{der}, PrivateKey: hostKey}
}
