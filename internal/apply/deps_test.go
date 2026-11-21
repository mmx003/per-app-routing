package apply

import (
	"fmt"
	"os"
	"testing"

	"golang.org/x/sys/unix"
)

func TestJournalStream(t *testing.T) {
	for _, tc := range []struct {
		env      string
		dev, ino uint64
		want     bool
	}{{"12:34", 12, 34, true}, {"12:34", 12, 35, false}, {"12:34", 13, 34, false}, {"", 0, 0, false}, {"x", 12, 34, false}} {
		if got := journalStream(tc.env, tc.dev, tc.ino); got != tc.want {
			t.Errorf("journalStream(%q, %d, %d) = %v, want %v", tc.env, tc.dev, tc.ino, got, tc.want)
		}
	}
}

// Унаследованная JOURNAL_STREAM не делает журналом терминал: <4> не печатается в stderr, который не то соединение.
func TestLiveJournalOnlyWhenStderrIsTheNamedStream(t *testing.T) {
	var st unix.Stat_t
	if err := unix.Fstat(int(os.Stderr.Fd()), &st); err != nil {
		t.Fatal(err)
	}
	t.Setenv("JOURNAL_STREAM", fmt.Sprintf("%d:%d", st.Dev+1, st.Ino))
	if liveJournal() || Live(nil).Journal {
		t.Fatal("JOURNAL_STREAM не про stderr принят за журнал")
	}
	t.Setenv("JOURNAL_STREAM", fmt.Sprintf("%d:%d", st.Dev, st.Ino))
	if !liveJournal() || !Live(nil).Journal {
		t.Fatal("JOURNAL_STREAM про stderr не узнан")
	}
	t.Setenv("JOURNAL_STREAM", "")
	if liveJournal() {
		t.Fatal("пустая переменная принята за журнал")
	}
}
