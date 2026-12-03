// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/hakobune8/arun/internal/rdad/localipc"
	"github.com/hakobune8/arun/internal/rdad/verifylink"
)

func main() {
	keyFile := flag.String("key", "", "private signing key")
	outputs := flag.String("outputs", "", "operator-owned directory for protected verification outputs")
	store := flag.String("store", "", "private job store")
	initKey := flag.String("init-key", "", "create a signing key and print its public key")
	socket := flag.String("connect", "", "forward one verification job to the independent Unix socket")
	flag.Parse()
	if err := run(*keyFile, *store, *outputs, *initKey, *socket); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(keyPath, store, outputs, initPath, socket string) error {
	if flag.NArg() != 0 {
		return errors.New("unexpected arguments")
	}
	if socket != "" {
		if keyPath != "" || store != "" || outputs != "" || initPath != "" {
			return errors.New("verification relay takes only -connect")
		}
		ctx, cancel := context.WithTimeout(context.Background(), 85*time.Second)
		defer cancel()
		job, err := io.ReadAll(io.LimitReader(os.Stdin, verifylink.MaxFrameBytes+1))
		if err != nil {
			return err
		}
		reply, err := localipc.Exchange(ctx, socket, job, verifylink.MaxFrameBytes)
		if err != nil {
			return err
		}
		_, err = io.Copy(os.Stdout, bytes.NewReader(reply))
		return err
	}
	if initPath != "" {
		if keyPath != "" || store != "" || outputs != "" {
			return errors.New("key initialization takes only -init-key")
		}
		pub, key, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			return err
		}
		f, err := os.OpenFile(initPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return err
		}
		_, err = f.Write(key.Seed())
		if err == nil {
			err = f.Sync()
		}
		if closeErr := f.Close(); err == nil {
			err = closeErr
		}
		if err != nil {
			os.Remove(initPath)
			return err
		}
		_, err = fmt.Fprintln(os.Stdout, hex.EncodeToString(pub))
		return err
	}
	if keyPath == "" || store == "" {
		return errors.New("verification requires -key and -store")
	}
	f, err := os.Open(keyPath)
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 || info.Size() != ed25519.SeedSize {
		return errors.New("invalid key file type, mode or size")
	}
	var seed [ed25519.SeedSize]byte
	if _, err := io.ReadFull(f, seed[:]); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 80*time.Second)
	defer cancel()
	return verifylink.ServeJob(ctx, os.Stdin, os.Stdout, store, outputs, ed25519.NewKeyFromSeed(seed[:]))
}
