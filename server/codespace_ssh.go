package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"
)

type pipeConn struct {
	r      io.ReadCloser
	w      io.WriteCloser
	cancel func()
}

func (p *pipeConn) Read(b []byte) (int, error)  { return p.r.Read(b) }
func (p *pipeConn) Write(b []byte) (int, error) { return p.w.Write(b) }
func (p *pipeConn) Close() error {
	_ = p.w.Close()
	_ = p.r.Close()
	if p.cancel != nil {
		p.cancel()
	}
	return nil
}
func (p *pipeConn) LocalAddr() net.Addr                { return dummyAddr("local") }
func (p *pipeConn) RemoteAddr() net.Addr               { return dummyAddr("codespace") }
func (p *pipeConn) SetDeadline(t time.Time) error      { return nil }
func (p *pipeConn) SetReadDeadline(t time.Time) error  { return nil }
func (p *pipeConn) SetWriteDeadline(t time.Time) error { return nil }

type dummyAddr string

func (d dummyAddr) Network() string { return "stdio" }
func (d dummyAddr) String() string  { return string(d) }

var keyGenMu sync.Mutex

// Use a custom key filename (NOT "codespaces.auto"): gh's selectSSHKeys() checks
// if -i matches automaticPrivateKeyPath and unconditionally invokes external
// ssh-keygen (missing on Android) when it does. Any other filename passed via -i
// is trusted directly by gh without touching ssh-keygen or ssh.
const customKeyFilename = "id_ed25519_ghmcp"

func ensureCodespaceSSHKey(homeDir string) (privPath string, signer ssh.Signer, err error) {
	keyGenMu.Lock()
	defer keyGenMu.Unlock()

	sshDir := filepath.Join(homeDir, ".ssh")
	if err := os.MkdirAll(sshDir, 0700); err != nil {
		return "", nil, err
	}
	privPath = filepath.Join(sshDir, customKeyFilename)
	pubPath := privPath + ".pub"

	if raw, err := os.ReadFile(privPath); err == nil {
		if s, err := ssh.ParsePrivateKey(raw); err == nil {
			if _, err := os.Stat(pubPath); err != nil {
				_ = os.WriteFile(pubPath, ssh.MarshalAuthorizedKey(s.PublicKey()), 0644)
			}
			return privPath, s, nil
		}
	}

	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return "", nil, err
	}
	pemBlock, err := ssh.MarshalPrivateKey(priv, "gh-mcp-android")
	if err != nil {
		return "", nil, err
	}
	privBytes := pem.EncodeToMemory(pemBlock)
	sshPub, err := ssh.NewPublicKey(pub)
	if err != nil {
		return "", nil, err
	}
	pubBytes := ssh.MarshalAuthorizedKey(sshPub)

	if err := os.WriteFile(privPath, privBytes, 0600); err != nil {
		return "", nil, err
	}
	if err := os.WriteFile(pubPath, pubBytes, 0644); err != nil {
		return "", nil, err
	}
	signer, err = ssh.NewSignerFromKey(priv)
	if err != nil {
		return "", nil, err
	}
	return privPath, signer, nil
}

func runCodespaceSSH(ctx context.Context, cfg ServerConfig, codespace, user, command string, stdinData []byte) (string, string, int, error) {
	if strings.TrimSpace(codespace) == "" {
		return "", "", -1, errors.New("codespace name is required")
	}
	privPath, signer, err := ensureCodespaceSSHKey(cfg.HomeDir)
	if err != nil {
		return "", "", -1, fmt.Errorf("ssh key setup: %w", err)
	}

	users := []string{user}
	if strings.TrimSpace(user) == "" {
		users = []string{"codespace", "vscode", "root"}
	}

	var lastErr error
	for _, u := range users {
		stdout, stderr, code, err := execViaGhStdio(ctx, cfg, codespace, privPath, signer, u, command, stdinData)
		if err == nil {
			return stdout, stderr, code, nil
		}
		lastErr = err
		if !strings.Contains(strings.ToLower(err.Error()), "unable to authenticate") {
			break
		}
	}
	return "", "", -1, lastErr
}

func execViaGhStdio(ctx context.Context, cfg ServerConfig, codespace, privPath string, signer ssh.Signer, user, command string, stdinData []byte) (string, string, int, error) {
	subCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	cmd := exec.CommandContext(subCtx, cfg.GhBin, "codespace", "ssh", "-c", codespace, "--stdio", "--", "-i", privPath)
	cmd.Env = cfg.ghEnv()

	var ghStderr bytes.Buffer
	cmd.Stderr = &ghStderr

	stdinPipe, err := cmd.StdinPipe()
	if err != nil {
		return "", "", -1, err
	}
	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		return "", "", -1, err
	}
	if err := cmd.Start(); err != nil {
		return "", "", -1, fmt.Errorf("start gh stdio tunnel: %w", err)
	}
	defer func() {
		cancel()
		_ = cmd.Wait()
	}()

	conn := &pipeConn{r: stdoutPipe, w: stdinPipe, cancel: cancel}
	sshCfg := &ssh.ClientConfig{
		User:            user,
		Auth:            []ssh.AuthMethod{ssh.PublicKeys(signer)},
		HostKeyCallback: ssh.InsecureIgnoreHostKey(),
		Timeout:         90 * time.Second,
	}

	c, chans, reqs, err := ssh.NewClientConn(conn, "codespace", sshCfg)
	if err != nil {
		extra := strings.TrimSpace(ghStderr.String())
		if extra != "" {
			return "", "", -1, fmt.Errorf("ssh handshake (%s): %w | gh stderr: %s", user, err, extra)
		}
		return "", "", -1, fmt.Errorf("ssh handshake (%s): %w", user, err)
	}
	client := ssh.NewClient(c, chans, reqs)
	defer client.Close()

	sess, err := client.NewSession()
	if err != nil {
		return "", "", -1, err
	}
	defer sess.Close()

	var outBuf, errBuf bytes.Buffer
	sess.Stdout = &outBuf
	sess.Stderr = &errBuf
	if len(stdinData) > 0 {
		sess.Stdin = bytes.NewReader(stdinData)
	}

	err = sess.Run(command)
	exitCode := 0
	if err != nil {
		var exitErr *ssh.ExitError
		if errors.As(err, &exitErr) {
			exitCode = exitErr.ExitStatus()
			return outBuf.String(), errBuf.String(), exitCode, nil
		}
		return outBuf.String(), errBuf.String(), -1, err
	}
	return outBuf.String(), errBuf.String(), exitCode, nil
}

func codespaceReadWriteFile(ctx context.Context, cfg ServerConfig, codespace, user, action, remotePath, content string, isBase64 bool) (string, error) {
	qPath := "'" + strings.ReplaceAll(remotePath, "'", "'\\''") + "'"
	switch action {
	case "read":
		out, errOut, code, err := runCodespaceSSH(ctx, cfg, codespace, user, "base64 "+qPath, nil)
		if err != nil {
			return "", err
		}
		if code != 0 {
			return "", fmt.Errorf("exit %d: %s", code, strings.TrimSpace(errOut))
		}
		if isBase64 {
			return strings.TrimSpace(out), nil
		}
		raw, err := base64.StdEncoding.DecodeString(strings.Join(strings.Fields(out), ""))
		if err != nil {
			return "", fmt.Errorf("decode file: %w", err)
		}
		return string(raw), nil
	case "write":
		var b64 string
		if isBase64 {
			b64 = content
		} else {
			b64 = base64.StdEncoding.EncodeToString([]byte(content))
		}
		cmd := fmt.Sprintf("mkdir -p \"$(dirname %s)\" && base64 -d > %s", qPath, qPath)
		_, errOut, code, err := runCodespaceSSH(ctx, cfg, codespace, user, cmd, []byte(b64))
		if err != nil {
			return "", err
		}
		if code != 0 {
			return "", fmt.Errorf("exit %d: %s", code, strings.TrimSpace(errOut))
		}
		return "ok", nil
	default:
		return "", fmt.Errorf("unknown action %q (use read or write)", action)
	}
}
