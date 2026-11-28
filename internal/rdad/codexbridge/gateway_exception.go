// Copyright 2026 ARUN Authors
// SPDX-License-Identifier: Apache-2.0

package codexbridge

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math/big"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// Review of a single WebSocket operation. Only the operator can install this
// receipt. It supplies a technical measurement and grants no currency release.
type gatewayException struct {
	Protocol                      string
	Reservation                   SendReservation
	PriceVersion, CLIOutputSHA256 string
	Binding                       struct{ ExecutionID, GatewayCallID, GatewayTraceID, KeyAlias, BillingKey, Credential, Team string }
	Gateway                       struct{ RequestID, Session, KeyAlias, Credential, Status, Team, Model, TokensDisplay string }
	Terminal                      json.RawMessage
	Billing                       struct {
		Day, BeforeKey, AfterKey, BeforeCSV, AfterCSV               string
		InputNanoUSD, CachedNanoUSD, Write30mNanoUSD, OutputNanoUSD int64
	}
}

var simpleDecimal = regexp.MustCompile(`^\d{1,15}(\.\d{1,32})?$`)

// Key filters are supplied by the operator; the export does not include a
// request identifier. Require a single USD row for the requested UTC day.
func dayCost(csvText, day string) (*big.Rat, error) {
	r := csv.NewReader(strings.NewReader(csvText))
	header, err := r.Read()
	if err != nil {
		return nil, err
	}
	cols := map[string]int{}
	for i, k := range header {
		if _, ok := cols[k]; ok {
			return nil, errors.New("duplicate cost column")
		}
		cols[k] = i
	}
	for _, k := range []string{"start_time_iso", "end_time_iso", "amount_value", "amount_currency"} {
		if _, ok := cols[k]; !ok {
			return nil, errors.New("missing daily cost column")
		}
	}
	date, err := time.Parse(time.DateOnly, day)
	if err != nil {
		return nil, err
	}
	var found *big.Rat
	for {
		row, err := r.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		midnight := func(s string) string { return strings.TrimSuffix(strings.TrimSuffix(s, "+00:00"), "Z") }
		if midnight(row[cols["start_time_iso"]]) != day+"T00:00:00" {
			continue
		}
		amount := row[cols["amount_value"]]
		if found != nil || midnight(row[cols["end_time_iso"]]) != date.AddDate(0, 0, 1).Format(time.DateOnly)+"T00:00:00" || row[cols["amount_currency"]] != "usd" || !simpleDecimal.MatchString(amount) {
			return nil, errors.New("ambiguous or invalid daily cost")
		}
		found, _ = new(big.Rat).SetString(amount)
	}
	if found == nil {
		return nil, errors.New("daily cost row missing")
	}
	return found, nil
}

func (e *gatewayException) check(dir string, s *SendReservation, p *ProviderReceipt) error {
	b, g := e.Binding, e.Gateway
	if e.Protocol != "staips-responses-websocket-v1" || e.Reservation != *s ||
		!validDigest(e.CLIOutputSHA256) || b.ExecutionID != s.Execution {
		return errors.New("exception belongs to a different operation")
	}
	if b.GatewayCallID != p.GatewayRequestID || g.RequestID != b.GatewayCallID ||
		b.GatewayTraceID == "" || b.GatewayTraceID == b.GatewayCallID || g.Session != b.GatewayTraceID {
		return errors.New("gateway request or trace differs from reviewed operation")
	}
	if b.KeyAlias == "" || g.KeyAlias != b.KeyAlias || b.Team == "" || g.Team != b.Team ||
		b.Credential == "" || g.Credential != b.Credential || g.Model != "openai/"+s.Model ||
		g.Status != "Success" || g.TokensDisplay != "0 ( 0 + 0 )" {
		return errors.New("gateway log differs from reviewed route or status")
	}
	terminalHash, err := readRecord(filepath.Join(dir, "terminal.sha256"))
	if err == nil && string(terminalHash) != digest(e.Terminal) {
		return errors.New("reviewed terminal differs from saved provider response")
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if p.RequestSHA256 != s.RequestSHA256 || p.Usage.Input != s.Input || p.Usage.Output > s.MaxOutput {
		return errors.New("provider differs from reserved request")
	}
	var count inputCount
	if err := loadJSON(filepath.Join(filepath.Dir(dir), "upstream-count", "count.json"), &count); err != nil {
		return err
	}
	if count.InputTokens != s.Input || count.RequestSHA256 != s.RequestSHA256 {
		return errors.New("official count mismatch")
	}
	var finance FinanceReceipt
	if err := loadJSON(filepath.Join(dir, "finance.json"), &finance); err != nil {
		return err
	}
	if finance.PriceVersion != e.PriceVersion || !finance.matches(s) {
		return errors.New("different price authority")
	}
	var zero int64
	raw, _ := json.Marshal(GatewayReceipt{g.RequestID, &zero, &zero})
	// A nonzero but discrepant observation is outside this exception.
	matches, err := filepath.Glob(filepath.Join(dir, "gateway-*.json"))
	if err != nil {
		return err
	}
	want := filepath.Join(dir, "gateway-"+digest(raw)+".json")
	if len(matches) != 1 || matches[0] != want {
		return errors.New("requires exclusively a measured 0/0 gateway observation")
	}
	saved, err := readRecord(want)
	if err != nil || !bytes.Equal(saved, raw) {
		return errors.New("original gateway observation differs")
	}
	return e.checkBilling(s, p)
}

func (e *gatewayException) checkBilling(s *SendReservation, p *ProviderReceipt) error {
	var ev struct {
		Type     string
		Response struct {
			ID, Status, Model string
			Completed         int64 `json:"completed_at"`
			Usage             struct {
				Details struct {
					Write *int64 `json:"cache_write_tokens"`
					TTL   struct {
						Short *int64 `json:"ttl_30m_tokens"`
						Long  *int64 `json:"ttl_12h_tokens"`
					} `json:"cache_write_tokens_details"`
				} `json:"input_tokens_details"`
			}
		}
	}
	if err := json.Unmarshal(e.Terminal, &ev); err != nil {
		return err
	}
	r := ev.Response
	u := r.Usage
	d := u.Details
	b := e.Billing
	observed, err := providerCompletion(s.RequestSHA256, p.GatewayRequestID, e.Terminal)
	if err != nil || observed != *p || r.Model != s.Model || r.Completed <= 0 ||
		time.Unix(r.Completed, 0).UTC().Format(time.DateOnly) != b.Day {
		return errors.New("terminal response differs from the provider receipt or billing day")
	}
	if d.Write == nil || *d.Write < 0 || *d.Write > p.Usage.Input-p.Usage.Cached ||
		d.TTL.Short == nil || *d.TTL.Short != *d.Write || d.TTL.Long == nil || *d.TTL.Long != 0 {
		return errors.New("unaccounted cache pricing category")
	}
	if e.Binding.BillingKey == "" || b.BeforeKey != e.Binding.BillingKey || b.AfterKey != b.BeforeKey {
		return errors.New("different billing key filter")
	}
	before, err := dayCost(b.BeforeCSV, b.Day)
	if err != nil {
		return err
	}
	after, err := dayCost(b.AfterCSV, b.Day)
	if err != nil {
		return err
	}
	cost := new(big.Int)
	for _, term := range [][2]int64{{p.Usage.Input - p.Usage.Cached - *d.Write, b.InputNanoUSD}, {p.Usage.Cached, b.CachedNanoUSD}, {*d.Write, b.Write30mNanoUSD}, {p.Usage.Output, b.OutputNanoUSD}} {
		if term[0] < 0 || term[1] <= 0 {
			return errors.New("invalid price or terminal counters")
		}
		cost.Add(cost, new(big.Int).Mul(big.NewInt(term[0]), big.NewInt(term[1])))
	}
	delta := new(big.Rat).Sub(after, before)
	if delta.Sign() <= 0 || delta.Cmp(new(big.Rat).SetFrac(cost, big.NewInt(1000000000))) != 0 {
		return errors.New("billing delta does not match terminal cost")
	}
	return nil
}

// RecordGatewayException binds the operator-reviewed bytes to an active
// dispatch. Replays can only install the identical receipt.
func (r *Receiver) RecordGatewayException(ctx context.Context, id, reviewSHA string, raw []byte) error {
	if len(raw) > maxRecord || !validDigest(reviewSHA) || digest(raw) != reviewSHA {
		return errors.New("unreviewed exception packet")
	}
	job, _, _, err := r.meteredJob(id)
	if err != nil {
		return err
	}
	if r.Authorize == nil {
		return errors.New("missing dispatch authority")
	}
	if err := r.Authorize(ctx, job); err != nil {
		return err
	}
	dir, s, err := r.upstreamState(id)
	if err != nil {
		return err
	}
	var p ProviderReceipt
	if err := loadJSON(filepath.Join(dir, "provider.json"), &p); err != nil {
		return err
	}
	var e gatewayException
	if err := json.Unmarshal(raw, &e); err != nil {
		return err
	}
	if err := e.check(dir, &s, &p); err != nil {
		return err
	}
	// Keep the zero counters available to finance and ordinary gateway readback.
	return publish(filepath.Join(dir, "technical-exception.json"), raw)
}

func checkGatewayMeasurement(dir string, s *SendReservation, p *ProviderReceipt, cli *Output) error {
	var g GatewayReceipt
	err := loadJSON(filepath.Join(dir, "gateway.json"), &g)
	if err == nil {
		if g.RequestID != p.GatewayRequestID || g.Input == nil || g.Output == nil || *g.Input != p.Usage.Input || *g.Output != p.Usage.Output {
			return errors.New("gateway and provider token counters differ")
		}
		return nil
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	var e gatewayException
	if err = loadJSON(filepath.Join(dir, "technical-exception.json"), &e); err != nil {
		return fmt.Errorf("gateway readback: %w", err)
	}
	if e.CLIOutputSHA256 != cli.CLIOutputSHA256 {
		return errors.New("different recovered CLI output")
	}
	return e.check(dir, s, p)
}
