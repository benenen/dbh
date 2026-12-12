package redis

import (
	"reflect"
	"testing"
)

func TestSplitArgs(t *testing.T) {
	for _, tt := range []struct {
		line string
		want []string
	}{
		{"", nil},
		{"  GET   key ", []string{"GET", "key"}},
		{`SET k "a b\n\x41\"" 'it\'s \n'`, []string{"SET", "k", "a b\nA\"", `it's \n`}},
		{`SET k ""`, []string{"SET", "k", ""}},
		{`SET k a"b`, []string{"SET", "k", `a"b`}},
		{"SET k 你好", []string{"SET", "k", "你好"}},
	} {
		got, err := splitArgs(tt.line)
		if err != nil || !reflect.DeepEqual(got, tt.want) {
			t.Errorf("splitArgs(%q) = %q, %v; want %q", tt.line, got, err, tt.want)
		}
	}
	for _, line := range []string{`GET "open`, `GET 'open`, `GET "a"b`} {
		if _, err := splitArgs(line); err == nil {
			t.Errorf("splitArgs(%q) succeeded", line)
		}
	}
}

func TestReplyRows(t *testing.T) {
	r := replyRows(map[any]any{"b": []any{"x", int64(1)}, "a": nil})
	var got [][]any
	for r.Next() {
		row, _ := r.Row()
		got = append(got, row.Values)
	}
	want := [][]any{{"a", nil}, {"b", `["x",1]`}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("rows = %q; want %q", got, want)
	}
}

func TestReplyRowBounds(t *testing.T) {
	for n := range 17 {
		values := make([]any, n)
		for i := range values {
			values[i] = int64(i)
		}
		r := replyRows(values)
		if _, err := r.Row(); err == nil {
			t.Fatal("unexpected row before Next")
		}
		for _, v := range values {
			if !r.Next() {
				t.Fatal("early EOF")
			}
			row, err := r.Row()
			if err != nil || len(row.Values) != 1 || row.Values[0] != v {
				t.Fatalf("want %v, got %v %v", v, row, err)
			}
		}
		if r.Next() {
			t.Fatal("extra row")
		}
	}
}
