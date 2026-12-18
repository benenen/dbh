package sqlite

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/benenen/dbh/internal/database"
)

type libSQLConn struct {
	mu          sync.Mutex
	pipelineURL string
	streamURL   string
	baton       string
	bearerToken string
	user        string
	pass        string
	client      *http.Client
}

type hranaPipelineRequest struct {
	Baton    string               `json:"baton,omitempty"`
	Requests []hranaStreamRequest `json:"requests"`
}

type hranaStreamRequest struct {
	Type string     `json:"type"`
	Stmt *hranaStmt `json:"stmt,omitempty"`
}

type hranaStmt struct {
	SQL      string       `json:"sql"`
	Args     []hranaValue `json:"args,omitempty"`
	WantRows bool         `json:"want_rows"`
}

type hranaValue struct {
	Type   string `json:"type"`
	Value  any    `json:"value,omitempty"`
	Base64 string `json:"base64,omitempty"`
}

type hranaPipelineResponse struct {
	Baton   string              `json:"baton"`
	BaseURL string              `json:"base_url"`
	Results []hranaStreamResult `json:"results"`
}

type hranaStreamResult struct {
	Type     string              `json:"type"`
	Response *hranaExecuteResult `json:"response,omitempty"`
	Error    *hranaError         `json:"error,omitempty"`
}

type hranaError struct {
	Message string `json:"message"`
	Code    string `json:"code"`
}

type hranaExecuteResult struct {
	Type   string           `json:"type"`
	Result *hranaStmtResult `json:"result,omitempty"`
}

type hranaStmtResult struct {
	Cols []hranaCol    `json:"cols"`
	Rows [][]hranaCell `json:"rows"`
}

type hranaCol struct {
	Name string `json:"name"`
}

type hranaCell struct {
	Type   string          `json:"type"`
	Value  json.RawMessage `json:"value"`
	Base64 string          `json:"base64"`
}

func openLibSQL(ctx context.Context, dsn string, dial database.Dial) (database.Connection, error) {
	parsed, err := url.Parse(strings.TrimSpace(dsn))
	if err != nil || parsed.Host == "" {
		return nil, fmt.Errorf("invalid libSQL connection URI")
	}

	q := parsed.Query()
	tlsParam := strings.TrimSpace(q.Get("tls"))
	switch strings.ToLower(parsed.Scheme) {
	case "libsql":
		if strings.EqualFold(tlsParam, "false") || tlsParam == "0" {
			parsed.Scheme = "http"
		} else {
			parsed.Scheme = "https"
		}
	case "libsql+https", "https":
		parsed.Scheme = "https"
	case "libsql+http", "http":
		parsed.Scheme = "http"
	default:
		return nil, fmt.Errorf("invalid libSQL connection URI")
	}

	bearerToken := firstNonEmpty(q.Get("authToken"), q.Get("auth_token"), q.Get("token"))
	insecure := strings.EqualFold(q.Get("insecure"), "true") || q.Get("insecure") == "1"
	q.Del("authToken")
	q.Del("auth_token")
	q.Del("token")
	q.Del("insecure")
	q.Del("tls")
	parsed.RawQuery = q.Encode()

	var user, pass string
	if parsed.User != nil {
		user = parsed.User.Username()
		pass, _ = parsed.User.Password()
		parsed.User = nil
	}

	parsed.Path = strings.TrimRight(parsed.Path, "/") + "/v2/pipeline"
	parsed.RawPath = ""

	transport := &http.Transport{
		Proxy:               http.ProxyFromEnvironment,
		MaxIdleConns:        10,
		IdleConnTimeout:     90 * time.Second,
		TLSHandshakeTimeout: 10 * time.Second,
	}
	if dial != nil {
		transport.DialContext = dial
		transport.Proxy = nil
	}
	if insecure {
		transport.TLSClientConfig = &tls.Config{InsecureSkipVerify: true}
	}

	conn := &libSQLConn{
		pipelineURL: parsed.String(),
		bearerToken: bearerToken,
		user:        user,
		pass:        pass,
		client:      &http.Client{Transport: transport},
	}

	rows, err := conn.Query(ctx, "SELECT 1")
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	_ = rows.Close()
	return conn, nil
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

func (c *libSQLConn) activeURL() string {
	if c.streamURL != "" {
		return c.streamURL
	}
	return c.pipelineURL
}

func (c *libSQLConn) Query(ctx context.Context, text string, args ...any) (database.Rows, error) {
	encodedArgs := make([]hranaValue, len(args))
	for i, arg := range args {
		encodedArgs[i] = encodeHranaValue(arg)
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	payload := hranaPipelineRequest{
		Baton: c.baton,
		Requests: []hranaStreamRequest{{
			Type: "execute",
			Stmt: &hranaStmt{
				SQL:      text,
				Args:     encodedArgs,
				WantRows: true,
			},
		}},
	}
	status, body, err := c.post(ctx, c.activeURL(), payload)
	if err != nil {
		return nil, err
	}
	if status < 200 || status >= 300 {
		return nil, formatLibSQLError(status, body)
	}

	var resp hranaPipelineResponse
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil, fmt.Errorf("unexpected libSQL response: %w", err)
	}
	c.baton = resp.Baton
	if resp.BaseURL != "" {
		if base, err := url.Parse(resp.BaseURL); err == nil && base.Scheme != "" && base.Host != "" {
			base.Path = strings.TrimRight(base.Path, "/") + "/v2/pipeline"
			base.RawPath = ""
			c.streamURL = base.String()
		}
	}

	if len(resp.Results) == 0 {
		return database.NewValueRows(nil, nil), nil
	}
	res := resp.Results[0]
	if res.Type == "error" && res.Error != nil {
		if res.Error.Code != "" {
			return nil, fmt.Errorf("libsql (%s): %s", res.Error.Code, res.Error.Message)
		}
		return nil, fmt.Errorf("libsql: %s", res.Error.Message)
	}
	if res.Response == nil || res.Response.Result == nil {
		return database.NewValueRows(nil, nil), nil
	}

	stmtRes := res.Response.Result
	if len(stmtRes.Cols) == 0 {
		return database.NewValueRows(nil, nil), nil
	}
	cols := make([]string, len(stmtRes.Cols))
	for i, col := range stmtRes.Cols {
		cols[i] = col.Name
	}
	values := make([][]any, len(stmtRes.Rows))
	for i, row := range stmtRes.Rows {
		rowVals := make([]any, len(cols))
		for j := 0; j < len(cols) && j < len(row); j++ {
			v, err := decodeHranaCell(row[j])
			if err != nil {
				return nil, err
			}
			rowVals[j] = v
		}
		values[i] = rowVals
	}
	return database.NewValueRows(cols, values), nil
}

func (c *libSQLConn) Exec(ctx context.Context, text string, args ...any) error {
	rows, err := c.Query(ctx, text, args...)
	if err != nil {
		return err
	}
	return rows.Close()
}

func (c *libSQLConn) Close() error {
	c.mu.Lock()
	baton := c.baton
	endpoint := c.activeURL()
	c.baton = ""
	c.streamURL = ""
	c.mu.Unlock()

	if baton != "" {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_, _, _ = c.post(ctx, endpoint, hranaPipelineRequest{
			Baton:    baton,
			Requests: []hranaStreamRequest{{Type: "close"}},
		})
		cancel()
	}
	c.client.CloseIdleConnections()
	return nil
}

func (c *libSQLConn) post(ctx context.Context, endpoint string, payload hranaPipelineRequest) (int, []byte, error) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return 0, nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(raw))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if c.bearerToken != "" {
		req.Header.Set("Authorization", "Bearer "+c.bearerToken)
	} else if c.user != "" || c.pass != "" {
		req.SetBasicAuth(c.user, c.pass)
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(resp.Body)
	return resp.StatusCode, data, err
}

func encodeHranaValue(v any) hranaValue {
	switch x := v.(type) {
	case nil:
		return hranaValue{Type: "null"}
	case int:
		return hranaValue{Type: "integer", Value: strconv.Itoa(x)}
	case int8:
		return hranaValue{Type: "integer", Value: strconv.FormatInt(int64(x), 10)}
	case int16:
		return hranaValue{Type: "integer", Value: strconv.FormatInt(int64(x), 10)}
	case int32:
		return hranaValue{Type: "integer", Value: strconv.FormatInt(int64(x), 10)}
	case int64:
		return hranaValue{Type: "integer", Value: strconv.FormatInt(x, 10)}
	case uint:
		return hranaValue{Type: "integer", Value: strconv.FormatUint(uint64(x), 10)}
	case uint8:
		return hranaValue{Type: "integer", Value: strconv.FormatUint(uint64(x), 10)}
	case uint16:
		return hranaValue{Type: "integer", Value: strconv.FormatUint(uint64(x), 10)}
	case uint32:
		return hranaValue{Type: "integer", Value: strconv.FormatUint(uint64(x), 10)}
	case uint64:
		return hranaValue{Type: "integer", Value: strconv.FormatUint(x, 10)}
	case float32:
		return hranaValue{Type: "float", Value: float64(x)}
	case float64:
		return hranaValue{Type: "float", Value: x}
	case bool:
		if x {
			return hranaValue{Type: "integer", Value: "1"}
		}
		return hranaValue{Type: "integer", Value: "0"}
	case []byte:
		return hranaValue{Type: "blob", Base64: base64.StdEncoding.EncodeToString(x)}
	case string:
		return hranaValue{Type: "text", Value: x}
	default:
		return hranaValue{Type: "text", Value: fmt.Sprint(x)}
	}
}

func decodeHranaCell(cell hranaCell) (any, error) {
	switch cell.Type {
	case "null":
		return nil, nil
	case "integer":
		var s string
		if json.Unmarshal(cell.Value, &s) == nil {
			n, err := strconv.ParseInt(s, 10, 64)
			if err != nil {
				return nil, fmt.Errorf("invalid libSQL integer %q: %w", s, err)
			}
			return n, nil
		}
		var n int64
		if err := json.Unmarshal(cell.Value, &n); err != nil {
			return nil, fmt.Errorf("invalid libSQL integer: %w", err)
		}
		return n, nil
	case "float":
		var f float64
		if json.Unmarshal(cell.Value, &f) == nil {
			return f, nil
		}
		var s string
		if json.Unmarshal(cell.Value, &s) == nil {
			f, err := strconv.ParseFloat(s, 64)
			if err != nil {
				return nil, fmt.Errorf("invalid libSQL float %q: %w", s, err)
			}
			return f, nil
		}
		return nil, fmt.Errorf("invalid libSQL float: %s", string(cell.Value))
	case "text":
		var s string
		if err := json.Unmarshal(cell.Value, &s); err != nil {
			return nil, fmt.Errorf("invalid libSQL text: %w", err)
		}
		return s, nil
	case "blob":
		data, err := base64.StdEncoding.DecodeString(cell.Base64)
		if err != nil {
			return nil, fmt.Errorf("invalid libSQL blob: %w", err)
		}
		return data, nil
	default:
		if len(cell.Value) == 0 {
			return nil, nil
		}
		return string(cell.Value), nil
	}
}

func formatLibSQLError(status int, body []byte) error {
	var errResp struct {
		Error   string `json:"error"`
		Message string `json:"message"`
	}
	if json.Unmarshal(body, &errResp) == nil {
		if msg := firstNonEmpty(errResp.Error, errResp.Message); msg != "" {
			return fmt.Errorf("libsql returned status %d: %s", status, msg)
		}
	}
	msg := strings.TrimSpace(string(body))
	if msg != "" {
		return fmt.Errorf("libsql returned status %d: %s", status, msg)
	}
	return fmt.Errorf("libsql returned status %d", status)
}
