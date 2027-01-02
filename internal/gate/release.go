package gate

import (
	"database/sql"

	"murilinho/internal/rules"
	"murilinho/internal/store"
)

const talkYears = 100

// TalkUntil says until when a conversation is released, or 0.
func TalkUntil(q interface {
	QueryRow(string, ...any) *sql.Row
}, conversation string) float64 {
	var until float64
	if conversation == "" || q.QueryRow("SELECT until FROM conversation_grants WHERE conversation=? AND until>?", conversation, store.Now()).Scan(&until) != nil {
		return 0
	}
	return until
}

// ReleaseTalk releases a conversation until the owner ends it.
func ReleaseTalk(tx *sql.Tx, conversation string) error {
	_, err := tx.Exec("INSERT OR REPLACE INTO conversation_grants(conversation,created,until) VALUES(?,?,?)", conversation, store.Now(), store.Now()+talkYears*365*86400)
	return err
}

// TalkCovers reports whether the conversation release covers this action.
// Unknown tools never are, and connectors only when their name is harmless.
func TalkCovers(db *sql.DB, root, conversation, method string, p Event) bool {
	if TalkUntil(db, conversation) == 0 {
		return false
	}
	held := rules.Held(root, method, p)
	return len(held) == 0 || rules.OnlyCluster(held) && ClusterReleased(db, conversation)
}

// ClusterReleased reports the separate release of changes in clusters.
func ClusterReleased(q interface {
	QueryRow(string, ...any) *sql.Row
}, conversation string) bool {
	var at float64
	return TalkUntil(q, conversation) > 0 && q.QueryRow("SELECT value FROM config WHERE key=?", clusterKey(conversation)).Scan(&at) == nil
}

// ReleaseCluster adds it to a conversation already released.
func ReleaseCluster(tx *sql.Tx, conversation string) error {
	_, err := tx.Exec("INSERT OR REPLACE INTO config(key,value) VALUES(?,?)", clusterKey(conversation), store.Now())
	return err
}

func clusterKey(conversation string) string { return "talk_cluster:" + conversation }

// End takes the release of a conversation back, including the one of clusters.
func End(tx *sql.Tx, conversation string) error {
	if _, err := tx.Exec("DELETE FROM config WHERE key=?", clusterKey(conversation)); err != nil {
		return err
	}
	_, err := tx.Exec("DELETE FROM conversation_grants WHERE conversation=?", conversation)
	return err
}
