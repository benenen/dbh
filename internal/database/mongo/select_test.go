package mongo

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"go.mongodb.org/mongo-driver/v2/bson"
)

func TestParseSelect(t *testing.T) {
	q, err := parseSelect(`-- comment
 seLect name, profile.age FROM "user-data"
 WHERE (age >= 18 AND age < 30 OR active = true) AND name LIKE '%A._[x]%'
 ORDER BY profile.age DESC, name LIMIT 5 OFFSET 2;`)
	if err != nil {
		t.Fatal(err)
	}
	if q.collection != "user-data" || q.limit != 5 || q.offset != 2 || !reflect.DeepEqual(q.fields, []string{"name", "profile.age"}) || !reflect.DeepEqual(q.sort, bson.D{{Key: "profile.age", Value: -1}, {Key: "name", Value: 1}}) {
		t.Fatalf("%+v", q)
	}
	data, err := bson.MarshalExtJSON(q.filter, false, false)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"$and":[{"$or":[{"$and":[{"age":{"$gte":18}},{"age":{"$lt":30}}]},{"active":{"$eq":true}}]},{"name":{"$regularExpression":{"pattern":"\\A.*A\\..\\[x\\].*\\z","options":"s"}}}]}`
	if string(data) != want {
		t.Fatalf("got %s", data)
	}
	q, err = parseSelect("SELECT count(*) AS total FROM `user-list` WHERE name = 'A''B;C' LIMIT 2, 1")
	if err != nil || !q.count || q.fields[0] != "total" || q.offset != 2 || q.limit != 1 || q.filter[0].Value.(bson.D)[0].Value != "A'B;C" {
		t.Fatalf("%+v %v", q, err)
	}
	q, err = parseSelect("SELECT * FROM docs WHERE _id = ObjectId('507f1f77bcf86cd799439011')")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := q.filter[0].Value.(bson.D)[0].Value.(bson.ObjectID); !ok {
		t.Fatal(q.filter)
	}
}

func TestInvalidSelect(t *testing.T) {
	for _, query := range []string{
		"DELETE FROM x", "UPDATE x SET n = 1", "SELECT *", "SELECT * FROM x JOIN y ON x.id=y.id",
		"SELECT * FROM x WHERE n = NULL", "SELECT * FROM x WHERE n >", "SELECT * FROM x WHERE name LIKE 2",
		"SELECT * FROM x WHERE n IN ()", "SELECT * FROM x WHERE id = ObjectId('bad')",
		"SELECT * FROM x LIMIT -1", "SELECT * FROM x LIMIT 1, 2 OFFSET 3", "SELECT * FROM x WHERE name='bad",
		"SELECT * FROM x; DROP COLLECTION x", `SELECT * FROM x WHERE "$where" = 'foo'`,
		"SELECT * FROM x WHERE n=9223372036854775808", "SELECT * FROM x WHERE " + strings.Repeat("(", 80) + "n=1" + strings.Repeat(")", 80),
	} {
		if _, err := parseSelect(query); err == nil {
			t.Errorf("accepted %q", query)
		}
	}
}

func TestSelectZeroLimit(t *testing.T) {
	for _, query := range []string{"SELECT * FROM x LIMIT 0", "SELECT n FROM x LIMIT 0", "SELECT count(*) FROM x OFFSET 1"} {
		rows, err := (&connection{}).selectRows(context.Background(), query)
		if err != nil || rows.Next() {
			t.Fatalf("%s: %v", query, err)
		}
	}
}
func TestProjectedRow(t *testing.T) {
	row, err := projectedRow([]string{"id", "nested", "missing"}, map[string]any{"0": json.Number("9007199254740993"), "1": []any{true, nil}})
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(row.Object)
	if err != nil || string(b) != `{"id":9007199254740993,"nested":[true,null],"missing":null}` || row.Values[1] != "[true,null]" {
		t.Fatalf("%s %v %v", b, row.Values, err)
	}
}
