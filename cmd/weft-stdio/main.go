// Command weft-stdio relays NDJSON MCP traffic on stdin/stdout to weft's Streamable HTTP /mcp endpoint.
package main

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"
)

func main() {
	url := strings.TrimSpace(os.Getenv("WEFT_URL"))
	if url == "" {
		url = "http://localhost:3000/mcp"
	}
	clientID := randomClientID()
	if err := runRelay(os.Stdin, os.Stdout, os.Stderr, url, clientID, &http.Client{Timeout: 120 * time.Second}); err != nil {
		fmt.Fprintf(os.Stderr, "[weft stdio] %v\n", err)
		os.Exit(1)
	}
}

func randomClientID() string {
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("stdio-%08x", time.Now().UnixNano()&0xffffffff)
	}
	return "stdio-" + hex.EncodeToString(b[:])
}

func runRelay(in io.Reader, out io.Writer, errOut io.Writer, targetURL, clientID string, client *http.Client) error {
	if client == nil {
		client = &http.Client{Timeout: 120 * time.Second}
	}
	var (
		outMu     sync.Mutex
		sessionID string
	)
	writeLine := func(b []byte) {
		trimmed := bytes.TrimSpace(b)
		if len(trimmed) == 0 {
			return
		}
		var compacted bytes.Buffer
		if err := json.Compact(&compacted, trimmed); err == nil {
			trimmed = compacted.Bytes()
		} else {
			trimmed = bytes.ReplaceAll(trimmed, []byte("\n"), []byte(" "))
		}
		outMu.Lock()
		defer outMu.Unlock()
		_, _ = out.Write(trimmed)
		_, _ = out.Write([]byte("\n"))
	}

	writeRPCError := func(id json.RawMessage, msg string) {
		if len(id) == 0 || string(id) == "null" {
			return
		}
		payload := struct {
			JSONRPC string          `json:"jsonrpc"`
			ID      json.RawMessage `json:"id"`
			Error   struct {
				Code    int    `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		}{
			JSONRPC: "2.0",
			ID:      id,
		}
		payload.Error.Code = -32000
		payload.Error.Message = msg
		b, err := json.Marshal(payload)
		if err == nil {
			writeLine(b)
		}
	}

	br := bufio.NewReaderSize(in, 64*1024)
	for {
		line, err := br.ReadBytes('\n')
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) > 0 {
			var envelope map[string]json.RawMessage
			if jErr := json.Unmarshal(trimmed, &envelope); jErr != nil {
				if errOut != nil {
					fmt.Fprintf(errOut, "[weft stdio] invalid JSON on stdin: %v\n", jErr)
				}
			} else {
				reqID, hasID := envelope["id"]
				req, rErr := http.NewRequest(http.MethodPost, targetURL, bytes.NewReader(trimmed))
				if rErr != nil {
					if hasID {
						writeRPCError(reqID, fmt.Sprintf("weft unreachable at %s: %v", targetURL, rErr))
					}
				} else {
					req.Header.Set("Content-Type", "application/json")
					req.Header.Set("Accept", "application/json, text/event-stream")
					req.Header.Set("x-weft-client", clientID)
					if sessionID != "" {
						req.Header.Set("Mcp-Session-Id", sessionID)
					}
					resp, hErr := client.Do(req)
					if hErr != nil {
						if errOut != nil {
							fmt.Fprintf(errOut, "[weft stdio] %v\n", hErr)
						}
						if hasID {
							writeRPCError(reqID, fmt.Sprintf("weft unreachable at %s: %v", targetURL, hErr))
						}
					} else {
						if sid := strings.TrimSpace(resp.Header.Get("Mcp-Session-Id")); sid != "" {
							sessionID = sid
						}
						ct := strings.ToLower(resp.Header.Get("Content-Type"))
						switch {
						case strings.HasPrefix(ct, "text/event-stream"):
							streamSSEToStdout(resp.Body, writeLine)
						default:
							body, _ := io.ReadAll(io.LimitReader(resp.Body, 32*1024*1024))
							bodyTrim := bytes.TrimSpace(body)
							if len(bodyTrim) > 0 {
								var check map[string]json.RawMessage
								if json.Unmarshal(bodyTrim, &check) == nil && (check["jsonrpc"] != nil || check["result"] != nil || check["error"] != nil) {
									writeLine(bodyTrim)
								} else if resp.StatusCode >= 400 && hasID {
									writeRPCError(reqID, fmt.Sprintf("weft unreachable at %s: HTTP %d: %s", targetURL, resp.StatusCode, string(bodyTrim)))
								}
							} else if resp.StatusCode >= 400 && hasID {
								writeRPCError(reqID, fmt.Sprintf("weft unreachable at %s: HTTP %d", targetURL, resp.StatusCode))
							}
						}
						_ = resp.Body.Close()
					}
				}
			}
		}
		if err != nil {
			if err == io.EOF {
				return nil
			}
			return err
		}
	}
}

func streamSSEToStdout(r io.Reader, emit func([]byte)) {
	br := bufio.NewReaderSize(r, 32*1024)
	var dataBuf bytes.Buffer
	flush := func() {
		if dataBuf.Len() == 0 {
			return
		}
		emit(dataBuf.Bytes())
		dataBuf.Reset()
	}
	for {
		line, err := br.ReadString('\n')
		trimmed := strings.TrimRight(line, "\r\n")
		if trimmed == "" {
			flush()
		} else if strings.HasPrefix(trimmed, "data:") {
			part := strings.TrimPrefix(trimmed, "data:")
			part = strings.TrimPrefix(part, " ")
			if dataBuf.Len() > 0 {
				dataBuf.WriteByte('\n')
			}
			dataBuf.WriteString(part)
		}
		if err != nil {
			flush()
			return
		}
	}
}
