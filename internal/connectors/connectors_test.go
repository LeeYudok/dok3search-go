package connectors

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/LeeYudok/dok3search-go/internal/domain"
)

func TestSQLGuardValidation(t *testing.T) {
	valid := []string{
		"SELECT id, title, body FROM docs;",
		"WITH recent AS (SELECT * FROM docs) SELECT id, title FROM recent -- comment with DELETE",
		"SELECT id, 'DROP TABLE x;' AS literal FROM docs /* INSERT */",
	}
	for _, q := range valid {
		if _, err := ValidateReadOnlySelect(q); err != nil {
			t.Errorf("valid query rejected: %q -> %v", q, err)
		}
	}
	invalid := []string{
		"",
		"DELETE FROM docs",
		"SELECT 1; DROP TABLE docs",
		"SELECT * INTO OUTFILE '/tmp/x' FROM docs",
		"PRAGMA table_info(docs)",
	}
	for _, q := range invalid {
		if _, err := ValidateReadOnlySelect(q); err == nil {
			t.Errorf("invalid query accepted: %q", q)
		}
	}
}

type fakeRowReader struct {
	rows    []DbRow
	lastSQL string
}

func (f *fakeRowReader) QueryRows(sqlStr string, _ []DbParam) ([]DbRow, error) {
	f.lastSQL = sqlStr
	return f.rows, nil
}

func strPtr(s string) *string { return &s }

func TestRelationalAdapterDialectsAndTombstones(t *testing.T) {
	reader := &fakeRowReader{
		rows: []DbRow{
			{Columns: map[string]*string{"id": strPtr("1"), "title": strPtr("Doc 1"), "body": strPtr("Hello"), "deleted_at": nil}},
			{Columns: map[string]*string{"id": strPtr("2"), "title": strPtr("Doc 2"), "body": strPtr("Gone"), "deleted_at": strPtr("2026-12-01")}},
		},
	}
	for _, d := range []Dialect{DialectSQLite, DialectMySQL, DialectMariaDB, DialectPostgreSQL, DialectOracle} {
		adp, err := NewRelationalSourceAdapter(RelationalSourceConfig{
			Dialect:         d,
			SourceID:        "db-" + string(d),
			SourceLabel:     "DB",
			ConnectionLabel: "local",
			SelectQuery:     "SELECT id, title, body, deleted_at FROM articles",
			Columns:         ColumnMapping{IDColumn: "id", TitleColumn: "title", BodyColumn: "body"},
			CursorMode:      CursorIntegerPk,
			CursorColumn:    "id",
			TombstoneMode:   TombstoneDeletedAt,
			TombstoneColumn: "deleted_at",
			AclScope:        domain.PublicScope(),
			BatchLimit:      10,
		}, reader)
		if err != nil {
			t.Fatalf("dialect %s: %v", d, err)
		}
		batch, err := adp.Collect(nil)
		if err != nil {
			t.Fatalf("Collect(%s): %v", d, err)
		}
		if len(batch.Documents) != 1 || len(batch.DeletedIDs) != 1 || batch.NextCursor.IntVal != 2 {
			t.Fatalf("dialect %s unexpected batch: docs=%d del=%d cursor=%+v", d, len(batch.Documents), len(batch.DeletedIDs), batch.NextCursor)
		}
	}
}

func TestPostgresWireProtocolMockServer(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer ln.Close()

	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		br := bufio.NewReader(conn)
		// Read startup length + body.
		var lenBuf [4]byte
		_, _ = br.Read(lenBuf[:])
		sLen := int(binary.BigEndian.Uint32(lenBuf[:]))
		_, _ = br.Discard(sLen - 4)

		// Send AuthenticationOk + ReadyForQuery.
		_ = writePGMsg(conn, 'R', []byte{0, 0, 0, 0})
		_ = writePGMsg(conn, 'Z', []byte{'I'})

		for {
			mt, payload, err := readPGMsg(br)
			if err != nil || mt == 'X' {
				return
			}
			if mt == 'Q' {
				q := string(bytes.TrimRight(payload, "\x00"))
				if strings.HasPrefix(q, "SELECT") {
					// RowDescription: 1 col "title"
					var td bytes.Buffer
					_ = binary.Write(&td, binary.BigEndian, uint16(1))
					td.WriteString("title\x00")
					td.Write(make([]byte, 18))
					_ = writePGMsg(conn, 'T', td.Bytes())
					// DataRow: 1 col "PureGoPG"
					var dr bytes.Buffer
					_ = binary.Write(&dr, binary.BigEndian, uint16(1))
					_ = binary.Write(&dr, binary.BigEndian, int32(8))
					dr.WriteString("PureGoPG")
					_ = writePGMsg(conn, 'D', dr.Bytes())
				}
				_ = writePGMsg(conn, 'C', []byte("OK\x00"))
				_ = writePGMsg(conn, 'Z', []byte{'I'})
			}
		}
	}()

	reader, err := NewPostgresRowReader("postgres://alice:topsecret@" + ln.Addr().String() + "/testdb")
	if err != nil {
		t.Fatalf("NewPostgresRowReader: %v", err)
	}
	rows, err := reader.QueryRows("SELECT title FROM docs WHERE id > $1", []DbParam{{IsInt: true, IntVal: 0}})
	if err != nil || len(rows) != 1 {
		t.Fatalf("QueryRows = %+v, err=%v", rows, err)
	}
	if v, ok := rows[0].GetStr("title"); !ok || v != "PureGoPG" {
		t.Fatalf("row title = (%q,%v), want PureGoPG", v, ok)
	}
}

func TestMySQLWireProtocolMockServer(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer ln.Close()

	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		br := bufio.NewReader(conn)

		// Send HandshakeV10.
		var hs bytes.Buffer
		hs.WriteByte(10)
		hs.WriteString("8.0.0\x00")
		hs.Write([]byte{1, 0, 0, 0})
		hs.WriteString("12345678")
		hs.WriteByte(0)
		hs.Write(make([]byte, 18))
		hs.WriteString("abcdefghijkl\x00")
		_ = writeMySQLPacket(conn, 0, hs.Bytes())

		// Read auth response, send OK.
		_, seq, _ := readMySQLPacket(br)
		_ = writeMySQLPacket(conn, seq+1, []byte{0x00, 0, 0, 2, 0, 0, 0})

		// Read COM_QUERY.
		_, _, err = readMySQLPacket(br)
		if err != nil {
			return
		}
		// 1 column.
		_ = writeMySQLPacket(conn, 1, []byte{1})
		// Column definition: 4 empty lenenc strings + name "title"
		colDef := append([]byte{0, 0, 0, 0, 5}, []byte("title")...)
		_ = writeMySQLPacket(conn, 2, colDef)
		_ = writeMySQLPacket(conn, 3, []byte{0xFE, 0, 0, 2, 0})
		// Row: "PureGoMy"
		row := append([]byte{8}, []byte("PureGoMy")...)
		_ = writeMySQLPacket(conn, 4, row)
		_ = writeMySQLPacket(conn, 5, []byte{0xFE, 0, 0, 2, 0})
	}()

	reader, err := NewMySQLRowReader("mysql://bob:mysecret@" + ln.Addr().String() + "/testdb")
	if err != nil {
		t.Fatalf("NewMySQLRowReader: %v", err)
	}
	rows, err := reader.QueryRows("SELECT title FROM docs WHERE id > ?", []DbParam{{IsInt: true, IntVal: 0}})
	if err != nil || len(rows) != 1 {
		t.Fatalf("MySQL QueryRows = %+v, err=%v", rows, err)
	}
	if v, ok := rows[0].GetStr("title"); !ok || v != "PureGoMy" {
		t.Fatalf("row title = (%q,%v), want PureGoMy", v, ok)
	}
}

func TestGitRepoConnectorRealRepoIncremental(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	dir := t.TempDir()
	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@example.com",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, out)
		}
	}

	runGit("init", "-b", "main")
	_ = os.WriteFile(filepath.Join(dir, "a.md"), []byte("# A\nhello\n"), 0o644)
	runGit("add", ".")
	runGit("commit", "-m", "c1")

	conn := NewGitRepoConnector("repo1", dir, nil)
	b1, err := conn.CollectSince("")
	if err != nil || len(b1.Files) != 1 || b1.Files[0].RelativePath != "a.md" {
		t.Fatalf("initial collect = %+v, err=%v", b1, err)
	}

	_ = os.Remove(filepath.Join(dir, "a.md"))
	_ = os.WriteFile(filepath.Join(dir, "b.md"), []byte("# B\nworld\n"), 0o644)
	runGit("add", "-A")
	runGit("commit", "-m", "c2")

	b2, err := conn.CollectSince(b1.Revision)
	if err != nil || len(b2.Files) != 1 || b2.Files[0].RelativePath != "b.md" || len(b2.DeletedIDs) != 1 {
		t.Fatalf("incremental collect = %+v, err=%v", b2, err)
	}
}

// TestUpdatedAtFirstBatchOrdersByID: the next batch resumes after
// (timestamp, id), so the first batch must already order by both.
func TestUpdatedAtFirstBatchOrdersByID(t *testing.T) {
	adp, err := NewRelationalSourceAdapter(RelationalSourceConfig{
		Dialect: DialectSQLite, SourceID: "db", SourceLabel: "DB",
		SelectQuery:  "SELECT id, title, body, updated_at FROM articles",
		Columns:      ColumnMapping{IDColumn: "id", TitleColumn: "title", BodyColumn: "body"},
		CursorMode:   CursorUpdatedAt,
		CursorColumn: "updated_at",
		AclScope:     domain.PublicScope(),
		BatchLimit:   2,
	}, &fakeRowReader{})
	if err != nil {
		t.Fatal(err)
	}
	first, _ := adp.BuildQuery(nil)
	next, _ := adp.BuildQuery(&CursorValue{Kind: CursorUpdatedAt, TextVal: "2026-12-01", TieID: "2", HasCursor: true})
	for _, q := range []string{first, next} {
		if !strings.Contains(q, `"updated_at" ASC, "id" ASC`) {
			t.Fatalf("query must order by updated_at then id: %s", q)
		}
	}
}
