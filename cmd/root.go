/*
Copyright © 2025 Roman Geraskin

Permission is hereby granted, free of charge, to any person obtaining a copy
of this software and associated documentation files (the "Software"), to deal
in the Software without restriction, including without limitation the rights
to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
copies of the Software, and to permit persons to whom the Software is
furnished to do so, subject to the following conditions:

The above copyright notice and this permission notice shall be included in
all copies or substantial portions of the Software.

THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN
THE SOFTWARE.
*/
package cmd

import (
	"encoding/json"
	"fmt"
	"io"
	"log"
	"os"
	"strconv"
	"time"

	"github.com/ansxuman/go-touchid"
	"github.com/keybase/go-keychain"
	"github.com/spf13/cobra"
)

const (
	authMethod  = touchid.DeviceTypeAny
	accessGroup = ""
	// cacheKey is the service and label of the internal auth cache item. It is
	// reserved: `add` refuses it so a user secret cannot shadow the cache.
	cacheKey = "/kctouch/cache"
)

type cacheEntry struct {
	ForAttempts int       `json:"forAttempts"`
	ForTime     time.Time `json:"forTime"`
}

func (c cacheEntry) sameAs(other cacheEntry) bool {
	return c.ForAttempts == other.ForAttempts && c.ForTime.Equal(other.ForTime)
}

// cacheRequest holds the cache settings asked for on the command line.
// A nil field means the corresponding flag was not set.
type cacheRequest struct {
	forTime     *time.Time
	forAttempts *int
}

// rootCmd represents the base command when called without any subcommands
var rootCmd = &cobra.Command{
	Use:   "kctouch",
	Short: "A tool for managing keychain items with TouchID",
	Long:  "A tool for managing generic-password macOS Keychain items with TouchID authentication.",
}

// Execute adds all child commands to the root command and sets flags appropriately.
// This is called by main.main(). It only needs to happen once to the rootCmd.
func Execute(version string) {
	rootCmd.Version = version
	err := rootCmd.Execute()
	if err != nil {
		os.Exit(1)
	}
}

func init() {
	rootCmd.PersistentFlags().StringP("account", "a", "", "Account name")
	rootCmd.PersistentFlags().StringP("service", "s", "", "Service name (required for add, rm)")
	rootCmd.PersistentFlags().
		StringP("label", "l", "", "Label (if omitted, service name will be used)")
	// use strings for auth cache because want to handle empty values
	rootCmd.PersistentFlags().
		String("cache-for", "", "Cache auth for time (e.g. 1h, 10m, 10s), use 0 to invalidate")
	rootCmd.PersistentFlags().
		String("cache-n", "", "Cache auth for N auth requests, use 0 to invalidate")

	// Add verbose flag
	rootCmd.PersistentFlags().BoolP("verbose", "v", false, "Enable verbose logging")

	// Set up logging based on verbose flag
	rootCmd.PersistentPreRun = func(cmd *cobra.Command, args []string) {
		verbose, _ := cmd.Flags().GetBool("verbose")
		if !verbose {
			log.SetOutput(io.Discard)
		}
	}
}

// parseCacheRequest turns the raw --cache-for and --cache-n values into a
// cacheRequest. Parsing happens before authentication so that a malformed flag
// fails immediately instead of after a pointless TouchID prompt.
func parseCacheRequest(cacheForStr, cacheAttemptsStr string, now time.Time) (cacheRequest, error) {
	var req cacheRequest

	if cacheAttemptsStr != "" {
		attempts, err := strconv.Atoi(cacheAttemptsStr)
		if err != nil {
			return req, fmt.Errorf("failed to convert --cache-n to int: %w", err)
		}
		if attempts < 0 {
			return req, fmt.Errorf("--cache-n cannot be negative, got %d", attempts)
		}
		req.forAttempts = &attempts
	}

	if cacheForStr != "" {
		cacheFor, err := time.ParseDuration(cacheForStr)
		if err != nil {
			return req, fmt.Errorf("failed to convert --cache-for to duration: %w", err)
		}
		if cacheFor < 0 {
			return req, fmt.Errorf("--cache-for cannot be negative, got %s", cacheFor)
		}
		forTime := now.Add(cacheFor)
		req.forTime = &forTime
	}

	return req, nil
}

// resolveCache reports whether a fresh TouchID prompt is required and what the
// cache should hold afterwards.
//
// A requested cache window may only be opened or extended right after a
// successful biometric prompt. While an existing cache is being consumed a
// request is honored only if it shrinks the window, so repeatedly passing
// --cache-for (e.g. from a shell alias or a loop) cannot keep a single
// authentication alive indefinitely. Shrinking never needs authentication:
// giving up access is always safe, and it keeps `--cache-for 0` working as the
// documented way to invalidate the cache.
func resolveCache(
	cache cacheEntry,
	req cacheRequest,
	now time.Time,
	account string,
) (needAuth bool, next cacheEntry) {
	next = cache

	switch {
	case cache.ForTime.After(now):
		log.Printf("cached auth time is not expired for account '%s'", account)

	case cache.ForAttempts > 0:
		log.Printf("cached auth attempts are not expired for account '%s'", account)
		next.ForAttempts = cache.ForAttempts - 1

	default:
		log.Printf("have to auth for account '%s'", account)
		needAuth = true
	}

	if req.forTime != nil {
		if needAuth || req.forTime.Before(next.ForTime) {
			next.ForTime = *req.forTime
		} else {
			log.Printf("ignoring --cache-for: extending a live cache requires auth")
		}
	}

	if req.forAttempts != nil {
		if needAuth || *req.forAttempts < next.ForAttempts {
			next.ForAttempts = *req.forAttempts
		} else {
			log.Printf("ignoring --cache-n: extending a live cache requires auth")
		}
	}

	return needAuth, next
}

func storeCache(cache cacheEntry, account string) error {
	log.Printf("updating cache for account '%s': %+v", account, cache)

	cacheBytes, err := json.Marshal(cache)
	if err != nil {
		return fmt.Errorf("failed to marshal kctouch json: %w", err)
	}

	item := createKeychainItem(cacheKey, account, cacheKey, string(cacheBytes))

	err = keychain.AddItem(item)
	if err == keychain.ErrorDuplicateItem {
		err = keychain.UpdateItem(item, item)
	}

	if err != nil {
		return fmt.Errorf("failed to add/update keychain item: %w", err)
	}

	return nil
}

func getCache(account string) (cacheEntry, error) {
	var cache cacheEntry
	cacheBytes, err := keychain.GetGenericPassword(cacheKey, account, cacheKey, accessGroup)

	// something went wrong
	if err != nil {
		return cache, fmt.Errorf("failed to read the auth cache keychain item: %w", err)
	}

	// if cache bytes are nil, it's ok
	if cacheBytes == nil {
		log.Printf("cached auth is empty for account '%s'", account)
		return cache, nil
	}

	// A corrupt cache must not be able to lock the tool out: treat it as no
	// cache at all, which forces a TouchID prompt and overwrites it on write.
	if err := json.Unmarshal(cacheBytes, &cache); err != nil {
		log.Printf("ignoring unreadable cached auth for account '%s': %v", account, err)
		return cacheEntry{}, nil
	}

	log.Printf("found cached auth for account '%s': %+v", account, cache)
	return cache, nil
}

func auth(cmd *cobra.Command, reason string) error {
	account := cmd.Flag("account").Value.String()
	now := time.Now()

	req, err := parseCacheRequest(
		cmd.Flag("cache-for").Value.String(),
		cmd.Flag("cache-n").Value.String(),
		now,
	)
	if err != nil {
		return err
	}

	// try to retrieve cached auth
	cache, err := getCache(account)
	if err != nil {
		return err
	}

	needAuth, next := resolveCache(cache, req, now, account)

	if needAuth {
		success, err := touchid.Auth(authMethod, reason)
		if err != nil {
			return fmt.Errorf("authentication error: %w", err)
		}

		if !success {
			return fmt.Errorf("authentication failed")
		}
	}

	// only write when something actually changed
	if next.sameAs(cache) {
		return nil
	}

	if err := storeCache(next, account); err != nil {
		return fmt.Errorf("failed to update cache: %w", err)
	}

	return nil
}

func requireService(cmd *cobra.Command) error {
	if cmd.Flag("service").Value.String() == "" {
		return fmt.Errorf("required flag(s) \"service\" not set")
	}
	return nil
}

// requireWritableService rejects the service name kctouch keeps for its own auth
// cache: a user item stored there would collide with the cache entry.
func requireWritableService(cmd *cobra.Command) error {
	if err := requireService(cmd); err != nil {
		return err
	}
	if cmd.Flag("service").Value.String() == cacheKey {
		return fmt.Errorf("service name %q is reserved for the kctouch auth cache", cacheKey)
	}
	return nil
}

func composeForMsg(service, account, label string) string {
	forMsg := fmt.Sprintf("service='%s'", service)
	if account != "" {
		forMsg += fmt.Sprintf(" account='%s'", account)
	}
	if label != "" {
		forMsg += fmt.Sprintf(" label='%s'", label)
	}
	return forMsg
}
