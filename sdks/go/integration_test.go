package mynofy

import (
	"bytes"
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/mldsa"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"math"
	"math/big"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"
	pb "mynofy.local/sdk/go/protocol"
)

const topic = "local/events"

type fixture struct {
	dir, binary string
	key, other  *Key
	cfg         Config
}

func rustBinary(t *testing.T) string {
	t.Helper()
	if value := os.Getenv("MYNOFY_BIN"); value != "" {
		return value
	}
	return filepath.Join(repoRoot(t), "target/debug/mynofy")
}
func startFixture(t *testing.T, mode string) *fixture {
	t.Helper()
	if os.Getuid() == 0 {
		t.Fatal("run real service integration tests under a normal UID")
	}
	f := &fixture{dir: t.TempDir(), binary: rustBinary(t)}
	if err := os.Chmod(f.dir, 0700); err != nil {
		t.Fatal(err)
	}
	keypath := filepath.Join(f.dir, "rust.pk8")
	strict := mode == "pq-wss"
	keygen := []string{"keygen", "--out", keypath}
	if strict {
		keygen = append(keygen, "--algorithm", "ml-dsa-65")
	}
	if data, err := exec.Command(f.binary, keygen...).CombinedOutput(); err != nil {
		t.Fatalf("Rust keygen: %v %s", err, data)
	}
	keybytes, err := os.ReadFile(keypath)
	if err != nil {
		t.Fatal(err)
	}
	f.key, err = ParseKey(keybytes)
	if err != nil {
		t.Fatal(err)
	}
	f.other, err = GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(repoRoot(t), "config/scenarios/unix.json"))
	if err != nil {
		t.Fatal(err)
	}
	var cfg map[string]any
	if err = json.Unmarshal(raw, &cfg); err != nil {
		t.Fatal(err)
	}
	socket := filepath.Join(f.dir, "m.sock")
	cfg["service"] = map[string]any{"id": "local", "unix_socket": socket}
	f.cfg = Config{Owner: "local", Key: f.key, Socket: socket, Timeout: 2 * time.Second}
	var address string
	if mode == "wss" || strict {
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		address = listener.Addr().String()
		listener.Close()
		_, port, _ := net.SplitHostPort(address)
		cert, key, root := certificate(t, strict)
		ca := filepath.Join(f.dir, "ca.pem")
		keyfile := filepath.Join(f.dir, "server.key")
		certFile := filepath.Join(f.dir, "server.crt")
		if err = os.WriteFile(ca, root, 0600); err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(certFile, cert, 0600); err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(keyfile, key, 0600); err != nil {
			t.Fatal(err)
		}
		cfg["service"] = map[string]any{"id": "local", "listen": address, "require_post_quantum": strict, "tls": map[string]any{"certificate_file": certFile, "private_key_file": keyfile}}
		f.cfg = Config{Owner: "local", Key: f.key, URL: "wss://localhost:" + port, CAFile: ca, Timeout: 2 * time.Second}
	}
	clients := []any{}
	for _, key := range []*Key{f.key, f.other} {
		clients = append(clients, map[string]any{"client_id": key.ClientID(), "keys": []any{map[string]any{"algorithm": key.Algorithm(), "public_key": b64(key.PublicKey()), "valid_until": "2035-01-01T00:00:00Z"}}})
	}
	cfg["clients"] = clients
	topics := cfg["topics"].([]any)
	topics[0].(map[string]any)["acl"] = []any{map[string]any{"client_id": f.key.ClientID(), "allow": []string{"publish", "subscribe", "inspect_own"}}}
	limits := cfg["limits"].(map[string]any)
	limits["client_burst"] = 1000
	limits["client_requests_per_second"] = 1000
	cfg["security_storage"] = map[string]any{"directory": "security"}
	data, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(f.dir, "config.json")
	if err = os.WriteFile(file, data, 0600); err != nil {
		t.Fatal(err)
	}
	if output, err := exec.Command(f.binary, "security-init", "--config", file).CombinedOutput(); err != nil {
		t.Fatalf("initialize security: %v %s", err, output)
	}
	cmd := exec.Command(f.binary, "serve", "--config", file)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	cmd.Stdout = io.Discard
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	var waitErr error
	go func() { waitErr = cmd.Wait(); close(done) }()
	t.Cleanup(func() {
		cmd.Process.Signal(syscall.SIGTERM)
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			cmd.Process.Kill()
			<-done
		}
	})
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case <-done:
			t.Fatalf("service stopped: %v %s", waitErr, stderr.String())
		default:
		}
		if mode == "unix" {
			if _, err = os.Stat(socket); err == nil {
				return f
			}
		} else {
			conn, err := net.DialTimeout("tcp", address, 50*time.Millisecond)
			if err == nil {
				conn.Close()
				return f
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("startup deadline")
	return nil
}
func certificate(t *testing.T, strict bool) ([]byte, []byte, []byte) {
	t.Helper()
	generate := func() crypto.Signer {
		var key crypto.Signer
		var err error
		if strict {
			key, err = mldsa.GenerateKey(mldsa.MLDSA65())
		} else {
			key, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		}
		if err != nil {
			t.Fatal(err)
		}
		return key
	}
	now := time.Now()
	caKey, leafKey := generate(), generate()
	ca := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "test CA"},
		NotBefore: now.Add(-time.Minute), NotAfter: now.Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "localhost"},
		DNSNames: []string{"localhost"}, NotBefore: ca.NotBefore, NotAfter: ca.NotAfter,
		BasicConstraintsValid: true, KeyUsage: x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	root, err := x509.CreateCertificate(rand.Reader, ca, ca, caKey.Public(), caKey)
	if err != nil {
		t.Fatal(err)
	}
	issuer, err := x509.ParseCertificate(root)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.CreateCertificate(rand.Reader, template, issuer, leafKey.Public(), caKey)
	if err != nil {
		t.Fatal(err)
	}
	private, err := x509.MarshalPKCS8PrivateKey(leafKey)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: private}),
		pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: root})
}

func mustDial(t *testing.T, cfg Config) *Client {
	t.Helper()
	client, err := Dial(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { client.Close() })
	return client
}
func TestNativeRoundtrip(t *testing.T) {
	for _, mode := range []string{"unix", "wss"} {
		t.Run(mode, func(t *testing.T) {
			f := startFixture(t, mode)
			ctx := context.Background()
			c := mustDial(t, f.cfg)
			if c.Info().BootID == "" {
				t.Fatal("missing boot identity")
			}
			if c.Info().ClientID != f.key.ClientID() {
				t.Fatal("identity mismatch")
			}
			catalog, err := c.GetCatalog(ctx, "mynofy", 1)
			if err != nil || !bytes.Contains(catalog, []byte(`"catalog_id"`)) {
				t.Fatal("catalog", err)
			}
			rights, err := c.GetPermissions(ctx, topic)
			if err != nil || !strings.Contains(strings.Join(rights.Actions, ","), "publish") {
				t.Fatal("permissions", err)
			}
			opaque := []byte{0, 255, 'h', 'i'}
			first, err := c.Publish(ctx, topic, Bytes(opaque, "application/octet-stream"), nil)
			if err != nil {
				t.Fatal(err)
			}
			event := &pb.Event{Catalog: proto.Uint32(1), CatalogVersion: proto.Uint32(1), Category: proto.Uint32(12), Action: proto.Uint32(42), Status: proto.Uint32(2), Parameters: []*pb.Parameter{{Value: &pb.Parameter_U64{U64: math.MaxUint64}}, {Value: &pb.Parameter_I64{I64: math.MinInt64}}, {Value: &pb.Parameter_Bool{Bool: false}}}}
			second, err := c.Publish(ctx, topic, Event(event), nil)
			if err != nil {
				t.Fatal(err)
			}
			page, err := c.Poll(ctx, topic, "", 1)
			if err != nil || len(page.Items) != 1 || !page.GetHasMore() {
				t.Fatal("first page", err)
			}
			if page.Items[0].Message.GetProducerId() != c.Info().ClientID {
				t.Fatal("producer mismatch")
			}
			if !bytes.Equal(page.Items[0].Message.Payload.GetData(), opaque) {
				t.Fatal("opaque data changed")
			}

			next, err := c.Poll(ctx, topic, page.GetNextCursor(), 20)
			if err != nil || len(next.Items) != 1 || !proto.Equal(next.Items[0].Message.Payload.GetEvent(), event) {
				t.Fatal("event changed", err)
			}

			status, err := c.GetMessage(ctx, first.GetMessageId())
			if err != nil || status.Message.GetId() != first.GetMessageId() {
				t.Fatal("first message", err)
			}
			status, err = c.GetMessage(ctx, second.GetMessageId())
			if err != nil || status.Message.GetId() != second.GetMessageId() {
				t.Fatal("second message", err)
			}
			own, err := c.ListMessages(ctx, ListOptions{Topic: topic, Limit: 1})
			if err != nil || len(own.Items) != 1 || own.NextCursor == nil {
				t.Fatal("own page", err)
			}
			own, err = c.ListMessages(ctx, ListOptions{Topic: topic, Limit: 1, Cursor: own.GetNextCursor()})
			if err != nil || len(own.Items) != 1 {
				t.Fatal("own continuation", err)
			}
			empty, err := c.Poll(ctx, topic, next.GetNextCursor(), 20)
			if err != nil || len(empty.Items) != 0 {
				t.Fatal("cursor", err)
			}
			cfg := f.cfg
			cfg.Key = f.other
			denied := mustDial(t, cfg)
			_, err = denied.Publish(ctx, topic, Bytes([]byte("forbidden"), ""), nil)
			var refusal *BrokerError
			if !errors.As(err, &refusal) || refusal.Code != "forbidden" {
				t.Fatal("ACL not enforced", err)
			}
			if _, err = denied.GetCatalog(ctx, "mynofy", 1); err != nil {
				t.Fatal(err)
			}
		})
	}
}
func TestValidationAndAuthentication(t *testing.T) {
	f := startFixture(t, "unix")
	c := mustDial(t, f.cfg)
	ctx := context.Background()
	for _, payload := range []*pb.Payload{nil, Bytes(make([]byte, 4097), ""), Event(&pb.Event{Catalog: proto.Uint32(1), CatalogVersion: proto.Uint32(1), Category: proto.Uint32(999), Action: proto.Uint32(42), Status: proto.Uint32(2)})} {
		if _, err := c.Publish(ctx, topic, payload, nil); err == nil {
			t.Fatal("accepted invalid payload")
		}
	}
	if _, err := c.Poll(ctx, topic, "not-a-cursor", 20); err == nil {
		t.Fatal("accepted malformed cursor")
	}
	page, err := c.Poll(ctx, topic, "", 20)
	if err != nil || len(page.Items) != 0 {
		t.Fatal("validation had side effects", err)
	}
	until := time.Now().Add(30 * time.Second)
	if _, err = c.Publish(ctx, topic, Bytes(make([]byte, 4096), ""), &until); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"owner", "identity", "key"} {
		cfg := f.cfg
		switch mode {
		case "owner":
			cfg.Owner = "wrong"
		case "identity":
			cfg.ClientID = "client:wrong"
		case "key":
			cfg.Key, _ = GenerateKey()
		}
		client, err := Dial(ctx, cfg)
		if err == nil {
			client.Close()
			t.Fatalf("accepted wrong %s", mode)
		}
	}
}
func TestTLSVerification(t *testing.T) {
	f := startFixture(t, "wss")
	for _, mode := range []string{"hostname", "ca", "plaintext"} {
		cfg := f.cfg
		switch mode {
		case "hostname":
			cfg.URL = strings.ReplaceAll(cfg.URL, "localhost", "127.0.0.1")
		case "ca":
			cfg.CAFile = ""
		case "plaintext":
			cfg.URL = strings.ReplaceAll(cfg.URL, "wss:", "ws:")
		}
		if c, err := Dial(context.Background(), cfg); err == nil {
			c.Close()
			t.Fatalf("accepted %s", mode)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	cfg := f.cfg
	cfg.CAFile = filepath.Join(f.dir, "missing.pem")
	if c, err := Dial(ctx, cfg); !errors.Is(err, context.Canceled) {
		if c != nil {
			c.Close()
		}
		t.Fatalf("cancelled dial reached CA file processing: %v", err)
	}
}

func TestExplicitCABundleValidation(t *testing.T) {
	f := startFixture(t, "wss")
	classical, err := os.ReadFile(f.cfg.CAFile)
	if err != nil {
		t.Fatal(err)
	}
	_, _, pq := certificate(t, true)
	badDER := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: []byte{0x30, 0}})
	badPEM := []byte("-----BEGIN CERTIFICATE-----\n!\n-----END CERTIFICATE-----\n")
	decorated := "malformed CA certificate PEM boundary"
	sizeError := "CA file exceeds the 1 MiB limit"
	firstLine := bytes.IndexByte(classical, '\n') + 1
	bodyLine := firstLine + bytes.IndexByte(classical[firstLine:], '\n') + 1
	blankBody := bytes.Join([][]byte{classical[:bodyLine], []byte("\n \t\n"), classical[bodyLine:]}, nil)
	atLimit := append(bytes.Clone(classical), bytes.Repeat([]byte(" "), maxCAFileBytes-len(classical))...)
	tests := []struct {
		name       string
		bundle     []byte
		wantError  string
		checkPeers bool
	}{
		{"classical", classical, "", true},
		{"classical-crlf", bytes.ReplaceAll(classical, []byte("\n"), []byte("\r\n")), "", true},
		{"blank-lines-in-body", blankBody, "", true},
		{"at-size-limit", atLimit, "", true},
		{"over-size-limit", append(bytes.Clone(atLimit), '\n'), sizeError, true},
		{"mixed", bytes.Join([][]byte{classical, pq}, nil), "ML-DSA-65-only trust bundle", true},
		{"indented-begin", bytes.Join([][]byte{classical, []byte(" \t"), pq}, nil), decorated, true},
		{"bom-before-begin", bytes.Join([][]byte{classical, []byte("\xef\xbb\xbf"), pq}, nil), decorated, true},
		{"end-with-suffix", bytes.ReplaceAll(classical, []byte("-----END CERTIFICATE-----\n"),
			[]byte("-----END CERTIFICATE----- \n")), decorated, true},
		{"invalid-der", bytes.Join([][]byte{classical, badDER}, nil), "invalid CA certificate", true},
		{"invalid-pem-first", bytes.Join([][]byte{badPEM, classical}, nil), "malformed CA certificate PEM block", false},
		{"invalid-pem-last", bytes.Join([][]byte{classical, badPEM}, nil), "malformed CA certificate PEM block", false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			cfg := f.cfg
			cfg.CAFile = filepath.Join(f.dir, test.name+".pem")
			if err := os.WriteFile(cfg.CAFile, test.bundle, 0600); err != nil {
				t.Fatal(err)
			}
			c, err := Dial(context.Background(), cfg)
			if c != nil {
				defer c.Close()
			}
			accepted := test.wantError == ""
			if accepted && err != nil {
				t.Fatalf("Go rejected a valid CA bundle: %v", err)
			}
			if !accepted && (err == nil || !strings.Contains(err.Error(), cfg.CAFile) ||
				!strings.Contains(err.Error(), test.wantError)) {
				t.Fatalf("Go did not reject %s as a CA file error: %v", cfg.CAFile, err)
			}
			if !test.checkPeers {
				return
			}

			// Exercise the same CA file against the same owner with the Rust CLI
			// and, when available, the Python SDK installed by the CI runner.
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			keyPath := filepath.Join(f.dir, "rust.pk8")
			cmd := exec.CommandContext(ctx, f.binary, "client", "--url", cfg.URL, "--ca", cfg.CAFile,
				"--owner", cfg.Owner, "--key", keyPath)
			cmd.Stdin = strings.NewReader("{\"version\":1,\"type\":\"get_catalog\",\"id\":\"ca-file\",\"name\":\"mynofy\",\"catalog_version\":1}\n")
			output, err := cmd.CombinedOutput()
			if ctx.Err() != nil || (err == nil) != accepted ||
				(accepted && !bytes.Contains(output, []byte(`"type":"catalog"`))) {
				t.Fatalf("Rust CA validation: %v %s", err, output)
			}
			checkDiagnostic := test.wantError == decorated || test.wantError == sizeError
			if checkDiagnostic && (!bytes.Contains(output, []byte(cfg.CAFile)) ||
				!bytes.Contains(bytes.ToLower(output), []byte(strings.ToLower(test.wantError)))) {
				t.Fatalf("Rust did not report %q in %s: %s", test.wantError, cfg.CAFile, output)
			}
			if python := os.Getenv("MYNOFY_PYTHON"); python != "" {
				script := `import asyncio, sys
from pathlib import Path
from mynofy import Client, Key

async def main():
    url, ca, key, expected, expected_error = sys.argv[1:]
    try:
        client = await Client.connect_wss(url, owner="local", key=Key(Path(key).read_bytes()),
                                          ca_file=ca, timeout=2)
    except ValueError as error:
        assert expected == "reject"
        if expected_error:
            assert ca in str(error) and expected_error.lower() in str(error).lower(), str(error)
    else:
        async with client:
            assert expected == "accept"
            assert await client.get_catalog(name="mynofy", version=1)

asyncio.run(main())`
				expected := "reject"
				if accepted {
					expected = "accept"
				}
				expectedError := ""
				if checkDiagnostic {
					expectedError = test.wantError
				}
				cmd := exec.CommandContext(ctx, python, "-c", script, cfg.URL, cfg.CAFile, keyPath, expected, expectedError)
				if output, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("Python CA validation: %v %s", err, output)
				}
			}
		})
	}
}

func TestRotationAndCrossSDKKeys(t *testing.T) {
	f := startFixture(t, "unix")
	ctx := context.Background()
	c := mustDial(t, f.cfg)
	published, err := c.Publish(ctx, topic, Bytes([]byte("before rotation"), ""), nil)
	if err != nil {
		t.Fatal(err)
	}
	fresh, err := GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(f.dir, "new.pk8")
	if err = os.WriteFile(path, fresh.PrivateBytes(), 0600); err != nil {
		t.Fatal(err)
	}
	complete, err := c.Rotate(ctx, fresh)
	if err != nil || complete.GetClientId() != f.key.ClientID() {
		t.Fatal("rotation", err)
	}
	if old, err := Dial(ctx, f.cfg); err == nil {
		old.Close()
		t.Fatal("old key accepted")
	}
	cfg := f.cfg
	cfg.Key = fresh
	cfg.ClientID = f.key.ClientID()
	rotated := mustDial(t, cfg)
	status, err := rotated.GetMessage(ctx, published.GetMessageId())
	if err != nil || !bytes.Equal(status.Message.Payload.GetData(), []byte("before rotation")) {
		t.Fatal("ownership lost", err)
	}
	cmd := exec.Command(f.binary, "client", "--socket", cfg.Socket, "--owner", "local", "--key", path, "--client-id", cfg.ClientID)
	cmd.Stdin = strings.NewReader("{\"version\":1,\"type\":\"get_catalog\",\"id\":\"rust\",\"name\":\"mynofy\",\"catalog_version\":1}\n")
	if data, err := cmd.CombinedOutput(); err != nil || !bytes.Contains(data, []byte(`"type":"catalog"`)) {
		t.Fatalf("Rust key interoperability: %v %s", err, data)
	}
	if python := os.Getenv("MYNOFY_PYTHON"); python != "" {
		script := `import asyncio,sys
from pathlib import Path
from mynofy import Client,Key
async def main():
 async with await Client.connect_unix(sys.argv[1],owner="local",key=Key(Path(sys.argv[2]).read_bytes()),client_id=sys.argv[3]) as c:
  assert (await c.get_message(sys.argv[4])).message.payload.data == b"before rotation"
asyncio.run(main())`
		cmd = exec.Command(python, "-c", script, cfg.Socket, path, cfg.ClientID, published.GetMessageId())
		if data, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("Python interoperability: %v %s", err, data)
		}
	}
}

func TestPostQuantumNativeRoundtripAndRotation(t *testing.T) {
	f := startFixture(t, "pq-wss")
	ctx := context.Background()
	client := mustDial(t, f.cfg)
	published, err := client.Publish(ctx, topic, Bytes([]byte("PQ content"), ""), nil)
	if err != nil {
		t.Fatal(err)
	}
	fresh, err := GeneratePostQuantumKey()
	if err != nil {
		t.Fatal(err)
	}
	keyPath := filepath.Join(f.dir, "go-pq.pk8")
	if err := os.WriteFile(keyPath, fresh.PrivateBytes(), 0600); err != nil {
		t.Fatal(err)
	}
	result, err := client.Rotate(ctx, fresh)
	if err != nil || result.GetClientId() != f.key.ClientID() || result.GetTokenId() != fresh.TokenID() {
		t.Fatalf("ML-DSA-65 rotation: %v %v", result, err)
	}

	legacy := f.cfg
	legacy.Key = f.other
	if connection, err := Dial(ctx, legacy); err == nil {
		connection.Close()
		t.Fatal("strict owner accepted a registered Ed25519 credential")
	}
	rotatedConfig := f.cfg
	rotatedConfig.Key = fresh
	rotatedConfig.ClientID = f.key.ClientID()
	rotated := mustDial(t, rotatedConfig)
	msg, err := rotated.GetMessage(ctx, published.GetMessageId())
	if err != nil || !bytes.Equal(msg.GetMessage().GetPayload().GetData(), []byte("PQ content")) {
		t.Fatalf("original ownership after rotation: %v %v", msg, err)
	}
	cmd := exec.Command(f.binary, "client", "--url", f.cfg.URL, "--ca", f.cfg.CAFile,
		"--owner", f.cfg.Owner, "--key", keyPath, "--client-id", rotatedConfig.ClientID)
	cmd.Stdin = strings.NewReader("{\"version\":1,\"type\":\"get_catalog\",\"id\":\"pqc\",\"name\":\"mynofy\",\"catalog_version\":1}\n")
	if data, err := cmd.CombinedOutput(); err != nil || !bytes.Contains(data, []byte(`"type":"catalog"`)) {
		t.Fatalf("Rust reading Go ML-DSA-65 key: %v %s", err, data)
	}
}
