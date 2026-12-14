package repository_test

import (
	"context"
	"errors"
	"maps"
	"testing"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/shopnexus/server/internal/account/accounttest"
	accountdomain "github.com/shopnexus/server/internal/account/domain"
	"github.com/shopnexus/server/internal/chat/domain"
	"github.com/shopnexus/server/internal/chat/repository"
	"github.com/shopnexus/server/internal/platform/page"
	"github.com/shopnexus/server/internal/platform/postgres/pgtest"
)

// pair opens the conversation of two new accounts.
func pair(t *testing.T, db *pgxpool.Pool, s repository.Chats) (c domain.Conversation, a, b uuid.UUID) {
	t.Helper()
	a, b = accounttest.New(t, db), accounttest.New(t, db)
	c, err := s.OpenPair(context.Background(), domain.NewConversation(uuid.NewV7(), a, b, time.Now()))
	if err != nil {
		t.Fatal(err)
	}
	return c, a, b
}

// send adds a message of sender's to c.
func send(t *testing.T, s repository.Chats, c domain.Conversation, sender uuid.UUID, body string, photos ...uuid.UUID) domain.Message {
	t.Helper()
	m, err := domain.NewMessage(uuid.NewV7(), c.ID, sender, body, photos, nil, nil, false, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.AddMessage(context.Background(), m, uuid.Nil()); err != nil {
		t.Fatal(err)
	}
	return m
}

// marker reads account's read marker in conversation c.
func marker(t *testing.T, db *pgxpool.Pool, c, account uuid.UUID) uuid.UUID {
	t.Helper()
	var id uuid.UUID
	if err := db.QueryRow(context.Background(), `SELECT last_read_message_id FROM chat.conversation_members
WHERE conversation_id = @c AND account_id = @account`, pgx.StrictNamedArgs{"c": c, "account": account}).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func inbox(t *testing.T, s repository.Chats, viewer uuid.UUID, archived bool) []repository.InboxRow {
	t.Helper()
	box := domain.BoxInbox
	if archived {
		box = domain.BoxArchived
	}
	rows, err := s.Inbox(context.Background(), viewer, box, page.Request{})
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

func TestOpenPairOnce(t *testing.T) {
	t.Parallel()
	db := pgtest.New(t)
	s := repository.NewChats(db)
	ctx := context.Background()
	c, a, b := pair(t, db, s)
	again, err := s.OpenPair(ctx, domain.NewConversation(uuid.NewV7(), b, a, time.Now()))
	if err != nil || again.ID != c.ID {
		t.Fatalf("%v %v", again.ID, err)
	}
	ms, err := s.Members(ctx, c.ID)
	if err != nil || len(ms) != 2 {
		t.Fatalf("members: %v %v", ms, err)
	}
	for _, who := range []uuid.UUID{a, b} {
		if _, ok := ms[who]; !ok {
			t.Fatalf("%s is no member", who)
		}
	}
	if _, err = s.Get(ctx, uuid.NewV7()); !errors.Is(err, repository.ErrNotFound) {
		t.Fatalf("unknown: %v", err)
	}
}

func TestMessagesAndInbox(t *testing.T) {
	t.Parallel()
	db := pgtest.New(t)
	s := repository.NewChats(db)
	ctx := context.Background()
	c, a, b := pair(t, db, s)
	first := send(t, s, c, a, "Còn không?")
	if _, err := s.AddMessage(ctx, first, uuid.Nil()); err != nil {
		t.Fatal(err)
	}
	photo := send(t, s, c, b, "", uuid.NewV7())
	for _, c2 := range []struct {
		viewer uuid.UUID
		n      int
	}{{a, 1}, {b, 2}} {
		ms, err := s.Messages(ctx, c.ID, c2.viewer, page.Request{})
		if err != nil || len(ms) != c2.n {
			t.Fatalf("messages of %s: %d %v", c2.viewer, len(ms), err)
		}
	}
	rows := inbox(t, s, a, false)
	if len(rows) != 1 || rows[0].Last.ID() != first.ID() || rows[0].Other != b || rows[0].Unread != 0 {
		t.Fatalf("a's inbox: %+v", rows)
	}
	late := domain.RestoreMessage(photo.State())
	late.Failed("late")
	photo.Published(map[uuid.UUID]domain.Photo{photo.UploadIDs()[0]: {PhotoKey: "media/p.jpg", ThumbKey: "media/p_thumb.jpg"}})
	if err := s.SaveMessage(ctx, photo); err != nil {
		t.Fatal(err)
	}
	rows = inbox(t, s, a, false)
	if rows[0].Last.ID() != photo.ID() || rows[0].Unread != 1 {
		t.Fatalf("after the photo: %+v", rows)
	}
	if n, err := s.Unread(ctx, a); err != nil || n != 1 {
		t.Fatalf("unread %d %v", n, err)
	}
	if err := s.MarkRead(ctx, c.ID, a, photo.ID(), b); err != nil {
		t.Fatal(err)
	}
	if n, _ := s.Unread(ctx, a); n != 0 {
		t.Fatalf("unread after reading: %d", n)
	}
	// A message no longer processing is saved again by nobody.
	for _, again := range []domain.Message{photo, late} {
		if err := s.SaveMessage(ctx, again); !errors.Is(err, repository.ErrNotFound) {
			t.Fatalf("save a sent message: %v", err)
		}
	}
	var sent int
	if err := db.QueryRow(ctx, `SELECT count(*) FROM platform.events WHERE kind = 'message.sent' AND id = ANY(@ids)`,
		pgx.StrictNamedArgs{"ids": []uuid.UUID{first.ID(), photo.ID()}}).Scan(&sent); err != nil || sent != 2 {
		t.Fatalf("one message.sent per sent message: %d %v", sent, err)
	}
	got, err := s.GetMessage(ctx, photo.ID())
	if err != nil || got.Status() != domain.StatusSent || got.Photos()[0].PhotoKey != "media/p.jpg" {
		t.Fatalf("%+v %v", got.State(), err)
	}
	if err = s.DeleteMessage(ctx, first.ID()); err != nil {
		t.Fatal(err)
	}
	if _, err = s.GetMessage(ctx, first.ID()); !errors.Is(err, repository.ErrNotFound) {
		t.Fatalf("deleted: %v", err)
	}
}

func TestArchiveAndBlocks(t *testing.T) {
	t.Parallel()
	db := pgtest.New(t)
	s := repository.NewChats(db)
	ctx := context.Background()
	c, a, b := pair(t, db, s)
	send(t, s, c, b, "Chào")
	if err := s.SetArchived(ctx, c.ID, a, new(time.Now())); err != nil {
		t.Fatal(err)
	}
	if len(inbox(t, s, a, false)) != 0 || len(inbox(t, s, a, true)) != 1 {
		t.Fatal("archive")
	}
	if n, _ := s.Unread(ctx, a); n != 0 {
		t.Fatalf("archived unread counted: %d", n)
	}
	time.Sleep(10 * time.Millisecond)
	send(t, s, c, b, "Bạn ơi")
	if len(inbox(t, s, a, false)) != 1 || len(inbox(t, s, a, true)) != 0 {
		t.Fatal("a new message did not bring the conversation back")
	}
	if _, err := db.Exec(ctx, `INSERT INTO account.blocks (id, blocker_id, blocked_id, created_at) VALUES (@id, @a, @b, now())`,
		pgx.StrictNamedArgs{"id": uuid.NewV7(), "a": a, "b": b}); err != nil {
		t.Fatal(err)
	}
	if len(inbox(t, s, a, false)) != 0 {
		t.Fatal("the blocker still lists the conversation")
	}
	if len(inbox(t, s, b, false)) != 1 {
		t.Fatal("the blocked person lost it")
	}
}

func TestMarkReadNeverGoesBack(t *testing.T) {
	t.Parallel()
	db := pgtest.New(t)
	s := repository.NewChats(db)
	ctx := context.Background()
	c, a, b := pair(t, db, s)
	older, newer := send(t, s, c, b, "Một"), send(t, s, c, b, "Hai")
	if err := s.MarkRead(ctx, c.ID, a, newer.ID(), b); err != nil {
		t.Fatal(err)
	}
	if err := s.MarkRead(ctx, c.ID, a, older.ID(), b); err != nil {
		t.Fatal(err)
	}
	if got := marker(t, db, c.ID, a); got != newer.ID() {
		t.Fatalf("marker %v", got)
	}
}

func TestReadKeepsTheArchive(t *testing.T) {
	t.Parallel()
	db := pgtest.New(t)
	s := repository.NewChats(db)
	ctx := context.Background()
	c, a, b := pair(t, db, s)
	m := send(t, s, c, b, "Chào")
	if err := s.SetArchived(ctx, c.ID, a, new(time.Now())); err != nil {
		t.Fatal(err)
	}
	if err := s.MarkRead(ctx, c.ID, a, m.ID(), b); err != nil {
		t.Fatal(err)
	}
	if got, err := s.Members(ctx, c.ID); err != nil || got[a].ArchivedAt == nil || marker(t, db, c.ID, a) != m.ID() {
		t.Fatalf("%+v %v", got, err)
	}
	if err := s.SetArchived(ctx, c.ID, a, nil); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Members(ctx, c.ID); got[a].ArchivedAt != nil || marker(t, db, c.ID, a) != m.ID() {
		t.Fatalf("unarchive: %+v", got)
	}
}

func TestFindPair(t *testing.T) {
	t.Parallel()
	db := pgtest.New(t)
	s := repository.NewChats(db)
	ctx := context.Background()
	c, a, b := pair(t, db, s)
	for _, p := range [][2]uuid.UUID{{a, b}, {b, a}} {
		if got, err := s.FindPair(ctx, p[0], p[1]); err != nil || got.ID != c.ID {
			t.Fatalf("%v: %v %v", p, got.ID, err)
		}
	}
	if _, err := s.FindPair(ctx, a, accounttest.New(t, db)); !errors.Is(err, repository.ErrNotFound) {
		t.Fatalf("no conversation: %v", err)
	}
}

// updates lists the kinds of account's stream updates about conversation c.
func updates(t *testing.T, db *pgxpool.Pool, account, c uuid.UUID) []string {
	t.Helper()
	rows, err := db.Query(context.Background(), `SELECT kind FROM platform.account_updates
WHERE account_id = @account AND conversation_id = @c ORDER BY seq`, pgx.StrictNamedArgs{"account": account, "c": c})
	if err != nil {
		t.Fatal(err)
	}
	kinds, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return kinds
}

// A conversation marked unread counts 1 with nothing new and n with n new;
// a read clears the flag without moving the marker, and each change tells
// the member's own stream.
func TestMarkUnread(t *testing.T) {
	t.Parallel()
	db := pgtest.New(t)
	s := repository.NewChats(db)
	ctx := context.Background()
	c, a, b := pair(t, db, s)
	last := send(t, s, c, b, "Còn không?")
	if err := s.MarkRead(ctx, c.ID, a, last.ID(), b); err != nil {
		t.Fatal(err)
	}
	before := len(updates(t, db, a, c.ID))
	for range 2 {
		if err := s.MarkUnread(ctx, c.ID, a); err != nil {
			t.Fatal(err)
		}
	}
	if got := updates(t, db, a, c.ID); len(got) != before+1 || got[len(got)-1] != "read" {
		t.Fatalf("one update for the mark: %v", got)
	}
	if n, _ := s.Unread(ctx, a); n != 1 || inbox(t, s, a, false)[0].Unread != 1 {
		t.Fatalf("marked, nothing new: %d", n)
	}
	send(t, s, c, b, "Alo?")
	send(t, s, c, b, "Bạn ơi?")
	if n, _ := s.Unread(ctx, a); n != 2 || inbox(t, s, a, false)[0].Unread != 2 {
		t.Fatalf("marked, two new: %d", n)
	}
	toA, toB := len(updates(t, db, a, c.ID)), len(updates(t, db, b, c.ID))
	if err := s.MarkRead(ctx, c.ID, a, last.ID(), b); err != nil {
		t.Fatal(err)
	}
	if marker(t, db, c.ID, a) != last.ID() {
		t.Fatal("the marker moved")
	}
	if n, _ := s.Unread(ctx, a); n != 2 {
		t.Fatalf("the flag is cleared, two remain: %d", n)
	}
	if got := updates(t, db, b, c.ID); len(got) != toB {
		t.Fatalf("a read that moves no marker tells the other nothing: %v", got)
	}
	if got := updates(t, db, a, c.ID); len(got) != toA+1 || got[len(got)-1] != "read" {
		t.Fatalf("clearing the flag tells the member: %v", got)
	}
	if err := s.MarkRead(ctx, c.ID, a, last.ID(), b); err != nil {
		t.Fatal(err)
	}
	if got := updates(t, db, a, c.ID); len(got) != toA+1 {
		t.Fatalf("a read that changes nothing tells nobody: %v", got)
	}
}

// pairWith opens the conversation of viewer and a new account.
func pairWith(t *testing.T, db *pgxpool.Pool, s repository.Chats, viewer uuid.UUID) (domain.Conversation, uuid.UUID) {
	t.Helper()
	other := accounttest.New(t, db)
	c, err := s.OpenPair(context.Background(), domain.NewConversation(uuid.NewV7(), viewer, other, time.Now()))
	if err != nil {
		t.Fatal(err)
	}
	return c, other
}

// Window lists sent messages with text up to a message, newest first;
// photo-only and unsent messages stay out.
func TestWindow(t *testing.T) {
	t.Parallel()
	db := pgtest.New(t)
	s := repository.NewChats(db)
	ctx := context.Background()
	c, a, b := pair(t, db, s)
	first := send(t, s, c, a, "Còn không bạn?")
	second := send(t, s, c, b, "Còn bạn")
	photo, err := domain.NewMessage(uuid.NewV7(), c.ID, b, "", []uuid.UUID{uuid.NewV7()}, nil, nil, false, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.AddMessage(ctx, photo, uuid.Nil()); err != nil {
		t.Fatal(err)
	}
	third := send(t, s, c, a, "Cọc trước được không?")

	got, err := s.Window(ctx, c.ID, uuid.UUID{}, 20)
	if err != nil || len(got) != 3 || got[0].ID() != third.ID() || got[2].ID() != first.ID() {
		t.Fatalf("newest: %d %v", len(got), err)
	}
	if got, err = s.Window(ctx, c.ID, second.ID(), 20); err != nil || len(got) != 2 || got[0].ID() != second.ID() {
		t.Fatalf("up to the second: %d %v", len(got), err)
	}
	if got, err = s.Window(ctx, c.ID, uuid.UUID{}, 1); err != nil || len(got) != 1 || got[0].ID() != third.ID() {
		t.Fatalf("one: %d %v", len(got), err)
	}
}

// support opens a ticket's chat of a new account with ShopNexus.
func support(t *testing.T, db *pgxpool.Pool, s repository.Chats) (domain.Conversation, uuid.UUID) {
	t.Helper()
	person := accounttest.New(t, db)
	c, err := s.OpenSupport(context.Background(), domain.NewSupportConversation(uuid.NewV7(), person, time.Now()))
	if err != nil {
		t.Fatal(err)
	}
	return c, person
}

func TestSupportChatsStayOutOfTheInbox(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := pgtest.New(t)
	s := repository.NewChats(db)
	c, person := support(t, db, s)
	send(t, s, c, accountdomain.ShopNexusID, "Chào bạn")
	if rows := inbox(t, s, person, false); len(rows) != 0 {
		t.Fatalf("inbox %+v", rows)
	}
	if n, err := s.Unread(ctx, person); err != nil || n != 0 {
		t.Fatalf("unread %d, %v", n, err)
	}
	if n, err := s.SupportUnread(ctx, person); err != nil || n != 1 {
		t.Fatalf("support unread %d, %v", n, err)
	}
	threads, err := s.Threads(ctx, person, []uuid.UUID{c.ID})
	last := threads[c.ID].Last
	if err != nil || threads[c.ID].Unread != 1 || last.Body() != "Chào bạn" {
		t.Fatalf("threads %+v, %v", threads, err)
	}
}

func TestThreadsReadTheFirstMessageToo(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := pgtest.New(t)
	s := repository.NewChats(db)
	c, person := support(t, db, s)
	send(t, s, c, person, "Lọc khu vực hay nhảy về Q.1")
	send(t, s, c, accountdomain.ShopNexusID, "Chào bạn")
	threads, err := s.Threads(ctx, person, []uuid.UUID{c.ID})
	th := threads[c.ID]
	if err != nil || th.First.Body() != "Lọc khu vực hay nhảy về Q.1" || th.Last.Body() != "Chào bạn" {
		t.Fatalf("threads %+v, %v", threads, err)
	}
}

func TestOpenSupportMakesANewChatEachTime(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := pgtest.New(t)
	s := repository.NewChats(db)
	a, person := support(t, db, s)
	b, err := s.OpenSupport(ctx, domain.NewSupportConversation(uuid.NewV7(), person, time.Now()))
	if err != nil || a.ID == b.ID || a.Kind != domain.KindSupport || b.Kind != domain.KindSupport {
		t.Fatalf("%+v %+v %v", a, b, err)
	}
	again, err := s.OpenSupport(ctx, a)
	if err != nil || again.ID != a.ID {
		t.Fatalf("a retried step: %+v %v", again, err)
	}
	if got, getErr := s.Get(ctx, a.ID); getErr != nil || got.Kind != domain.KindSupport {
		t.Fatalf("get %+v %v", got, getErr)
	}
	if _, err = s.FindPair(ctx, person, accountdomain.ShopNexusID); !errors.Is(err, repository.ErrNotFound) {
		t.Fatalf("a support chat is no pair: %v", err)
	}
}

func TestAQuoteIsStoredAndRead(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := pgtest.New(t)
	s := repository.NewChats(db)
	c, a, b := pair(t, db, s)
	first := send(t, s, c, a, "Còn bảo hành không?")
	reply, err := domain.NewMessage(uuid.NewV7(), c.ID, b, "Còn 3 tháng", nil, nil, new(first.ID()), false, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.AddMessage(ctx, reply, uuid.Nil()); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetMessage(ctx, reply.ID())
	if err != nil || got.ReplyTo() == nil || *got.ReplyTo() != first.ID() {
		t.Fatalf("reply_to %v, %v", got.ReplyTo(), err)
	}
}

func TestCountByKind(t *testing.T) {
	t.Parallel()
	db := pgtest.New(t)
	s := repository.NewChats(db)
	pair(t, db, s)
	pair(t, db, s)
	support(t, db, s)
	got, err := s.CountByKind(context.Background())
	if want := map[domain.ConversationKind]int{domain.KindPair: 2, domain.KindSupport: 1}; err != nil || !maps.Equal(got, want) {
		t.Fatalf("%v %v", got, err)
	}
}
