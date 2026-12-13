package main

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"
)

// The local observer endpoint needs no database login. Never follow redirects.
func preview(days string) error {
	n, err := strconv.Atoi(days)
	if err != nil || n < 1 || n > 36500 {
		return errors.New("expected retention days from 1 to 36500")
	}
	key, err := os.ReadFile(os.Getenv("RELAY_OBSERVER_KEY_FILE"))
	if err != nil {
		return errors.New("set RELAY_OBSERVER_KEY_FILE")
	}
	port := os.Getenv("RELAY_OBSERVER_PORT")
	if port == "" {
		port = "8180"
	}
	number, err := strconv.ParseUint(port, 10, 16)
	if err != nil || number == 0 {
		return errors.New("invalid observer port")
	}
	req, _ := http.NewRequest("GET", fmt.Sprintf("http://127.0.0.1:%d/observer/retention?days=%d", number, n), nil)
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(key)))
	client := http.Client{Timeout: 7 * time.Second, Transport: &http.Transport{}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := client.Do(req)
	if err != nil {
		return errors.New("local observer unavailable")
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return fmt.Errorf("retention preview unavailable (HTTP %d)", res.StatusCode)
	}
	_, err = io.Copy(os.Stdout, io.LimitReader(res.Body, 65536))
	return err
}
