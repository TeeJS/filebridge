package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"net"
	"net/http"
	"os"
	"strconv"
	"time"
)

// checkHealth reads only the public loopback liveness endpoint. In particular,
// it never parses deployment settings, opens state or reads a secret file.
func checkHealth(ctx context.Context, args []string) error {
	flags := flag.NewFlagSet("health", flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	address := flags.String("listen", "127.0.0.1:17331", "Numeric loopback address of the engine liveness endpoint")
	if err := flags.Parse(args); err != nil {
		return err
	}
	host, port, err := net.SplitHostPort(*address)
	ip := net.ParseIP(host)
	number, portErr := strconv.Atoi(port)
	if flags.NArg() != 0 || err != nil || ip == nil || !ip.IsLoopback() || portErr != nil || number < 1 || number > 65535 {
		return errors.New("health requires --listen with a numeric loopback IP and port")
	}
	transport := &http.Transport{Proxy: nil, DialContext: (&net.Dialer{Timeout: 2 * time.Second}).DialContext, DisableKeepAlives: true, MaxResponseHeaderBytes: 4096}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: 3 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+net.JoinHostPort(ip.String(), strconv.Itoa(number))+"/api/v1/health", nil)
	if err != nil {
		return errors.New("engine liveness check could not be prepared")
	}
	request.Header.Set("Accept", "application/json")
	response, err := client.Do(request)
	if err != nil {
		return errors.New("engine liveness check failed")
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return errors.New("engine liveness endpoint did not return success")
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, 1025))
	if err != nil || len(data) > 1024 {
		return errors.New("engine liveness response was invalid")
	}
	var value struct {
		Status  string `json:"status"`
		Version string `json:"version"`
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err = decoder.Decode(&value); err != nil || value.Status != "ok" || value.Version == "" || len(value.Version) > 100 {
		return errors.New("engine liveness response was invalid")
	}
	if err = decoder.Decode(new(any)); err != io.EOF {
		return errors.New("engine liveness response was invalid")
	}
	return nil
}
