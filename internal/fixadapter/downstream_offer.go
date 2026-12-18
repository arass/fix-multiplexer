package fixadapter

import (
	"bytes"
	"errors"

	"fix-multiplexer/internal/retention"
	"github.com/quickfixgo/quickfix"
)

var errUnconfirmed = errors.New("gateway: unconfirmed client sequence reset")

// A gateway-initiated reset starts with the outgoing reply. The triggering
// client Logon still belongs to the old session. QuickFIX/Go checks its
// number both before and after sending our reply, then consumes it. Keep
// that one Logon separate from the new engine store's inbound sequence 1.
type offerStore struct {
	quickfix.MessageStore
	oldLogon int
}

func (s *guardedStore) beginOffer(seq int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.trial = &offerStore{MessageStore: s.trial, oldLogon: seq}
}

func (o *offerStore) NextTargetMsgSeqNum() int {
	if o.oldLogon != 0 {
		return o.oldLogon
	}
	return o.MessageStore.NextTargetMsgSeqNum()
}

func (o *offerStore) consumeLogon() error {
	if o.oldLogon == 0 {
		// An unexpected reply was rejected. End this connection.
		return errUnconfirmed
	}
	o.oldLogon = 0
	return nil
}

func (o *offerStore) save(n int, b []byte, resetLogon bool) error {
	if n != o.NextSenderMsgSeqNum() {
		return errUnconfirmed
	}
	if n == 1 && resetLogon {
		return o.SaveMessageAndIncrNextSenderMsgSeqNum(n, b)
	}
	m := quickfix.NewMessage()
	if quickfix.ParseMessage(m, bytes.NewBuffer(b)) != nil {
		return errUnconfirmed
	}
	// At most one TestRequest and one terminal Logout or rejection. Never
	// send an old report, a new submission or a resend request on this store.
	if n == 2 && m.IsMsgTypeOf("1") || n == 3 && (m.IsMsgTypeOf("5") || m.IsMsgTypeOf("3") || m.IsMsgTypeOf("j")) {
		return o.SaveMessageAndIncrNextSenderMsgSeqNum(n, b)
	}
	return errUnconfirmed
}

func (s *guardedStore) commitOffer() error {
	return s.write(1024, func() error {
		offer, ok := s.trial.(*offerStore)
		if !ok || offer.oldLogon != 0 || offer.NextSenderMsgSeqNum() != 3 {
			return retention.ErrStorage
		}
		records, err := offer.GetMessages(1, 2)
		if err != nil || len(records) != 2 {
			return retention.ErrStorage
		}
		if err := s.MessageStore.Reset(); err != nil {
			return err
		}
		s.observer.ClientReset(s.id, s.clientNumber)
		for i, record := range records {
			if err := s.MessageStore.SaveMessageAndIncrNextSenderMsgSeqNum(i+1, record); err != nil {
				return err
			}
		}
		s.trial = nil
		// QuickFIX/Go consumes the confirming Heartbeat after FromAdmin.
		return nil
	})
}
