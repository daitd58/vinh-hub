package sport

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	mezon "github.com/quangledang23/mezon-sdk-go"
)

// Participant represents a confirmed match participant with their slots count.
type Participant struct {
	UserID      string `json:"user_id"`
	Username    string `json:"username"`
	DisplayName string `json:"display_name,omitempty"`
	Slots       int    `json:"slots"`
}

// BillItem represents a single participant's share in a badminton bill.
type BillItem struct {
	UserID      string     `json:"user_id"`
	Username    string     `json:"username"`
	DisplayName string     `json:"display_name,omitempty"`
	Slots       int        `json:"slots"`
	Amount      int64      `json:"amount"`
	Paid        bool       `json:"paid"`
	PaidAt      *time.Time `json:"paid_at,omitempty"`
}

// BillSession holds the current active payment/splitting session.
type BillSession struct {
	ID           string               `json:"id"`
	BillNumber   int                  `json:"bill_number,omitempty"`
	BillCode     string               `json:"bill_code,omitempty"`
	MatchDay     string               `json:"match_day"`
	MatchDate    string               `json:"match_date"`
	CourtFee     int64                `json:"court_fee"`
	ShuttleCount int                  `json:"shuttle_count"`
	ShuttlePrice int64                `json:"shuttle_price"`
	ShuttleFee   int64                `json:"shuttle_fee"`
	TotalAmount  int64                `json:"total_amount"`
	TotalSlots   int                  `json:"total_slots"`
	SlotPrice    int64                `json:"slot_price"`
	Items        map[string]*BillItem `json:"items"` // keyed by userID
	MessageID    string               `json:"message_id,omitempty"`
	CreatedAt    time.Time            `json:"created_at"`
}

// MatchRecord stores historical attendance of a completed match for stats & leaderboard.
type MatchRecord struct {
	SessionID   string        `json:"session_id"`
	MatchDay    string        `json:"match_day"`
	MatchDate   string        `json:"match_date"` // DD/MM/YYYY
	Attendees   []Participant `json:"attendees"`
	Absentees   []string      `json:"absentees"`
	CompletedAt time.Time     `json:"completed_at"`
}

// SplitBreakdown details the parsed court and shuttle fees.
type SplitBreakdown struct {
	CourtFee     int64
	ShuttleCount int
	ShuttlePrice int64
	ShuttleFee   int64
	TotalFee     int64
}

// LeaderboardEntry tracks aggregate attendance statistics for a member.
type LeaderboardEntry struct {
	Username    string
	Matches     int
	Slots       int
	Rate        float64
	AbsentCount int
}

// MatchSession holds all attendance, confirmation, and court state for a single match date.
type MatchSession struct {
	SessionID         string                 `json:"session_id"`
	CallTime          time.Time              `json:"call_time"`
	DiemDanhMessageID string                 `json:"diemdanh_message_id"`
	MatchDay          string                 `json:"match_day"`
	MatchDate         string                 `json:"match_date"` // DD/MM/YYYY
	MatchTime         string                 `json:"match_time"`
	Confirmed         bool                   `json:"confirmed"`
	Canceled          bool                   `json:"canceled,omitempty"`
	ConfirmedBy       string                 `json:"confirmed_by,omitempty"`
	ConfirmedAt       *time.Time             `json:"confirmed_at,omitempty"`
	CourtBooked       string                 `json:"court_booked,omitempty"`
	ReactionsGoing    map[string]string      `json:"reactions_going,omitempty"`
	ReactionsNotGoing map[string]string      `json:"reactions_not_going,omitempty"`
	GoingParticipants map[string]Participant `json:"going_participants,omitempty"`
}

// AttendanceState persists the check-in sessions, bills, and history.
type AttendanceState struct {
	SessionID                  string                   `json:"session_id"`          // e.g. "match-2026-11-17"
	CallTime                   time.Time                `json:"call_time"`           // when check-in was triggered
	DiemDanhMessageID          string                   `json:"diemdanh_message_id"` // message ID of the attendance call
	MatchDay                   string                   `json:"match_day"`           // e.g. "Thứ Ba"
	MatchDate                  string                   `json:"match_date"`          // e.g. "17/11/2026"
	MatchTime                  string                   `json:"match_time"`          // e.g. "18:00"
	Confirmed                  bool                     `json:"confirmed"`           // officially confirmed by admin
	ConfirmedBy                string                   `json:"confirmed_by,omitempty"`
	ConfirmedAt                *time.Time               `json:"confirmed_at,omitempty"`
	CourtBooked                string                   `json:"court_booked,omitempty"`
	LastDiemDanh               string                   `json:"last_diemdanh"`       // e.g. "2026-11-16_09"
	LastReminder               string                   `json:"last_reminder"`       // e.g. "2026-11-17_17"
	ReactionsGoing             map[string]string        `json:"reactions_going"`     // userID -> username (:cong1:)
	ReactionsNotGoing          map[string]string        `json:"reactions_not_going"` // userID -> username (:tru1:)
	GoingParticipants          map[string]Participant   `json:"going_participants,omitempty"`
	Sessions                   map[string]*MatchSession `json:"sessions,omitempty"` // keyed by DD/MM/YYYY
	PreviousMatchParticipants  []Participant            `json:"previous_match_participants,omitempty"`
	PreviousReactionsNotGoing  map[string]string        `json:"previous_reactions_not_going,omitempty"`
	PreviousMatchDay           string                   `json:"previous_match_day,omitempty"`
	PreviousMatchDate          string                   `json:"previous_match_date,omitempty"`
	PreviousDiemDanhMessageID  string                   `json:"previous_diemdanh_message_id,omitempty"`
	CustomPaymentQR            string                 `json:"custom_payment_qr,omitempty"`
	NextBillNumber             int                    `json:"next_bill_number,omitempty"`
	CurrentBill                *BillSession           `json:"current_bill,omitempty"`
	BillHistory                []BillSession          `json:"bill_history,omitempty"`
	MatchHistory               []MatchRecord          `json:"match_history,omitempty"`
	LastBXH                    string                 `json:"last_bxh,omitempty"`
}

// SummaryResult contains the parsed attendance details.
type SummaryResult struct {
	Going      []string
	TotalSlots int
	NotGoing   []string
	CourtInfo  string
	Notes      []string
	RawAI      string
}

// Config configures the badminton manager.
type Config struct {
	Enabled       bool
	ClanID        string
	ChannelID     string
	RoleID        string
	RoleName      string
	StatePath     string
	OpenAIKey     string
	OpenAIBaseURL string
	OpenAIModel   string
	GeminiKey     string
	PaymentQR     string
	AdminUserIDs  []string
	Timezone      *time.Location
	Log           *slog.Logger
}

// MessageSender sends messages with optional mentions to a Mezon channel.
type MessageSender interface {
	SendToChannel(ctx context.Context, channelID string, text string, opts *mezon.SendOptions) (string, error)
	ReactToMessage(ctx context.Context, channelID, messageID, emoji string) error
}

// Manager coordinates badminton attendance schedules, message recording, and AI summaries.
type Manager struct {
	cfg      Config
	sender   MessageSender
	log      *slog.Logger
	registry *UserRegistry

	mu    sync.Mutex
	state AttendanceState
}

// NewManager creates a badminton manager.
func NewManager(cfg Config, sender MessageSender) *Manager {
	if cfg.RoleName == "" {
		cfg.RoleName = "Vinh-CL"
	}
	if cfg.RoleID == "" {
		cfg.RoleID = "1840693979155271680"
	}
	if cfg.ChannelID == "" {
		cfg.ChannelID = "1840689219983380480"
	}
	if cfg.StatePath == "" {
		cfg.StatePath = "badminton_state.json"
	}
	if cfg.Timezone == nil {
		cfg.Timezone = time.FixedZone("ICT", 7*3600)
	}
	logger := cfg.Log
	if logger == nil {
		logger = slog.Default()
	}

	if len(cfg.AdminUserIDs) == 0 {
		cfg.AdminUserIDs = []string{"1783440675396653056"}
	}

	regPath := "clan_users.json"
	if cfg.StatePath != "" {
		regPath = filepath.Join(filepath.Dir(cfg.StatePath), "clan_users.json")
	}

	m := &Manager{
		cfg:      cfg,
		sender:   sender,
		log:      logger,
		registry: NewUserRegistry(regPath),
	}
	m.loadState()
	return m
}

// RegisterUser records or updates a clan user's profile in the registry.
func (m *Manager) RegisterUser(userID, username, clanNick, displayName string) {
	if m == nil || m.registry == nil {
		return
	}
	m.registry.Register(userID, username, clanNick, displayName)
}

// ResolveDisplayName resolves a member's userID or username to their Clan Nickname.
func (m *Manager) ResolveDisplayName(userID, username string) string {
	if m == nil || m.registry == nil {
		if username != "" {
			return strings.TrimPrefix(username, "@")
		}
		return userID
	}
	return m.registry.ResolveDisplayName(userID, username)
}

// IsAdmin returns true if the userID is authorized to confirm or cancel match schedules.
func (m *Manager) IsAdmin(userID string) bool {
	if userID == "1783440675396653056" {
		return true
	}
	if m == nil {
		return false
	}
	for _, id := range m.cfg.AdminUserIDs {
		if id == userID {
			return true
		}
	}
	return false
}

// IsConfirmed returns true if the active or any upcoming match session is officially confirmed.
func (m *Manager) IsConfirmed() bool {
	if m == nil {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ensureSessionsLocked()
	if m.state.Confirmed {
		return true
	}
	now := time.Now().In(m.cfg.Timezone)
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, m.cfg.Timezone)
	for _, s := range m.state.Sessions {
		if s == nil || !s.Confirmed {
			continue
		}
		if t, ok := m.parseSessionDate(s.MatchDate); ok && !t.Before(today) {
			return true
		}
	}
	return false
}

func (m *Manager) loadState() {
	m.mu.Lock()
	defer m.mu.Unlock()

	data, err := os.ReadFile(m.cfg.StatePath)
	if err == nil {
		var s AttendanceState
		if json.Unmarshal(data, &s) == nil {
			if s.ReactionsGoing == nil {
				s.ReactionsGoing = make(map[string]string)
			}
			if s.ReactionsNotGoing == nil {
				s.ReactionsNotGoing = make(map[string]string)
			}
			if s.GoingParticipants == nil {
				s.GoingParticipants = make(map[string]Participant)
			}
			if s.PreviousReactionsNotGoing == nil {
				s.PreviousReactionsNotGoing = make(map[string]string)
			}
			if s.Sessions == nil {
				s.Sessions = make(map[string]*MatchSession)
			}
			if s.MatchHistory == nil {
				s.MatchHistory = make([]MatchRecord, 0)
			}
			if s.BillHistory == nil {
				s.BillHistory = make([]BillSession, 0)
			}
			billNumSeq := 1
			for i := range s.BillHistory {
				if s.BillHistory[i].Items == nil {
					s.BillHistory[i].Items = make(map[string]*BillItem)
				}
				if s.BillHistory[i].BillNumber <= 0 {
					s.BillHistory[i].BillNumber = billNumSeq
					s.BillHistory[i].ID = strconv.Itoa(billNumSeq)
					s.BillHistory[i].BillCode = fmt.Sprintf("CL%d", billNumSeq)
				}
				if s.BillHistory[i].BillNumber >= billNumSeq {
					billNumSeq = s.BillHistory[i].BillNumber + 1
				}
			}
			if s.CurrentBill != nil {
				if s.CurrentBill.Items == nil {
					s.CurrentBill.Items = make(map[string]*BillItem)
				}
				if s.CurrentBill.BillNumber <= 0 {
					s.CurrentBill.BillNumber = billNumSeq
					s.CurrentBill.ID = strconv.Itoa(billNumSeq)
					s.CurrentBill.BillCode = fmt.Sprintf("CL%d", billNumSeq)
					billNumSeq++
				}
			}
			if s.NextBillNumber < billNumSeq {
				s.NextBillNumber = billNumSeq
			}
			for uid, uname := range s.ReactionsGoing {
				if _, ok := s.GoingParticipants[uid]; !ok {
					s.GoingParticipants[uid] = Participant{
						UserID:   uid,
						Username: uname,
						Slots:    1,
					}
				}
			}

			// Retroactive sanitization of historical and cached state
			if s.Confirmed && s.CourtBooked == "" && s.MatchDate == "18/11/2026" {
				s.CourtBooked = "Sân KT1 (đối diện Bệnh viện Mắt Sài Gòn)"
				if s.MatchTime == "" || s.MatchTime == "19:00" {
					s.MatchTime = "19:00 - 21:30"
				}
			}

			if m.registry != nil {
				for i := range s.MatchHistory {
					for j := range s.MatchHistory[i].Attendees {
						att := &s.MatchHistory[i].Attendees[j]
						att.Username = m.registry.ResolveDisplayName(att.UserID, att.Username)
						att.DisplayName = m.registry.ResolveDisplayName(att.UserID, att.DisplayName)
					}
					for j := range s.MatchHistory[i].Absentees {
						s.MatchHistory[i].Absentees[j] = m.registry.ResolveDisplayName("", s.MatchHistory[i].Absentees[j])
					}
				}
				for uid, uname := range s.ReactionsGoing {
					s.ReactionsGoing[uid] = m.registry.ResolveDisplayName(uid, uname)
				}
				for uid, uname := range s.ReactionsNotGoing {
					s.ReactionsNotGoing[uid] = m.registry.ResolveDisplayName(uid, uname)
				}
				for uid, uname := range s.PreviousReactionsNotGoing {
					s.PreviousReactionsNotGoing[uid] = m.registry.ResolveDisplayName(uid, uname)
				}
				for _, sess := range s.Sessions {
					if sess == nil {
						continue
					}
					for uid, uname := range sess.ReactionsGoing {
						sess.ReactionsGoing[uid] = m.registry.ResolveDisplayName(uid, uname)
					}
					for uid, uname := range sess.ReactionsNotGoing {
						sess.ReactionsNotGoing[uid] = m.registry.ResolveDisplayName(uid, uname)
					}
					for uid, p := range sess.GoingParticipants {
						p.Username = m.registry.ResolveDisplayName(p.UserID, p.Username)
						p.DisplayName = m.registry.ResolveDisplayName(p.UserID, p.DisplayName)
						sess.GoingParticipants[uid] = p
					}
				}
				for uid, p := range s.GoingParticipants {
					p.Username = m.registry.ResolveDisplayName(p.UserID, p.Username)
					p.DisplayName = m.registry.ResolveDisplayName(p.UserID, p.DisplayName)
					s.GoingParticipants[uid] = p
				}
				for i := range s.PreviousMatchParticipants {
					p := &s.PreviousMatchParticipants[i]
					p.Username = m.registry.ResolveDisplayName(p.UserID, p.Username)
					p.DisplayName = m.registry.ResolveDisplayName(p.UserID, p.DisplayName)
				}
				for i := range s.BillHistory {
					for k, it := range s.BillHistory[i].Items {
						it.Username = m.registry.ResolveDisplayName(it.UserID, it.Username)
						it.DisplayName = m.registry.ResolveDisplayName(it.UserID, it.DisplayName)
						s.BillHistory[i].Items[k] = it
					}
				}
				if s.CurrentBill != nil {
					for k, it := range s.CurrentBill.Items {
						it.Username = m.registry.ResolveDisplayName(it.UserID, it.Username)
						it.DisplayName = m.registry.ResolveDisplayName(it.UserID, it.DisplayName)
						s.CurrentBill.Items[k] = it
					}
				}
			}

			m.state = s
			m.ensureSessionsLocked()
			m.syncLegacyViewsLocked(m.state.MatchDate)
			m.log.Info("loaded badminton attendance state",
				"session", s.SessionID,
				"sessions_count", len(m.state.Sessions),
				"reactions_going", len(s.ReactionsGoing), "reactions_not_going", len(s.ReactionsNotGoing),
				"participants", len(s.GoingParticipants), "matches_history", len(s.MatchHistory),
				"bills_history", len(s.BillHistory), "next_bill_number", s.NextBillNumber)
			return
		}
	}
	m.state = AttendanceState{
		ReactionsGoing:            make(map[string]string),
		ReactionsNotGoing:         make(map[string]string),
		GoingParticipants:         make(map[string]Participant),
		Sessions:                  make(map[string]*MatchSession),
		PreviousReactionsNotGoing: make(map[string]string),
		BillHistory:               make([]BillSession, 0),
		MatchHistory:              make([]MatchRecord, 0),
		NextBillNumber:            1,
	}
}

func (m *Manager) saveStateLocked() {
	data, err := json.MarshalIndent(m.state, "", "  ")
	if err == nil {
		_ = os.WriteFile(m.cfg.StatePath, data, 0644)
	}
}

func initSessionMaps(s *MatchSession) {
	if s.ReactionsGoing == nil {
		s.ReactionsGoing = make(map[string]string)
	}
	if s.ReactionsNotGoing == nil {
		s.ReactionsNotGoing = make(map[string]string)
	}
	if s.GoingParticipants == nil {
		s.GoingParticipants = make(map[string]Participant)
	}
}

func (m *Manager) parseSessionDate(dateStr string) (time.Time, bool) {
	if dateStr == "" {
		return time.Time{}, false
	}
	loc := m.cfg.Timezone
	if loc == nil {
		loc = time.Local
	}
	t, err := time.ParseInLocation("02/01/2006", dateStr, loc)
	if err != nil {
		return time.Time{}, false
	}
	return t, true
}

func (m *Manager) sessionParticipantsLocked(s *MatchSession) []Participant {
	if s == nil {
		return nil
	}
	var out []Participant
	for _, p := range s.GoingParticipants {
		disp := m.ResolveDisplayName(p.UserID, p.Username)
		if disp == "" {
			disp = m.ResolveDisplayName(p.UserID, p.DisplayName)
		}
		if disp == "" {
			disp = p.Username
		}
		slots := p.Slots
		if slots <= 0 {
			slots = 1
		}
		out = append(out, Participant{
			UserID:      p.UserID,
			Username:    disp,
			DisplayName: disp,
			Slots:       slots,
		})
	}
	if len(out) == 0 {
		for uid, uname := range s.ReactionsGoing {
			disp := m.ResolveDisplayName(uid, uname)
			if disp == "" {
				disp = uname
			}
			out = append(out, Participant{UserID: uid, Username: disp, DisplayName: disp, Slots: 1})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].Username < out[j].Username
	})
	return out
}

func (m *Manager) sessionAbsenteesLocked(s *MatchSession) []string {
	if s == nil {
		return nil
	}
	absentees := make([]string, 0, len(s.ReactionsNotGoing))
	for uid, uname := range s.ReactionsNotGoing {
		disp := m.ResolveDisplayName(uid, uname)
		if disp == "" {
			disp = uname
		}
		if disp == "" {
			disp = uid
		}
		absentees = append(absentees, disp)
	}
	sort.Strings(absentees)
	return absentees
}

func (m *Manager) removeMatchHistoryByDateLocked(matchDate string) {
	if matchDate == "" || len(m.state.MatchHistory) == 0 {
		return
	}
	filtered := m.state.MatchHistory[:0]
	for _, h := range m.state.MatchHistory {
		if h.MatchDate != matchDate {
			filtered = append(filtered, h)
		}
	}
	m.state.MatchHistory = filtered
}

func (m *Manager) syncMatchHistoryForSessionLocked(s *MatchSession, completedAt time.Time) {
	if s == nil || s.MatchDate == "" {
		return
	}
	if s.Canceled {
		m.removeMatchHistoryByDateLocked(s.MatchDate)
		return
	}
	attendees := m.sessionParticipantsLocked(s)
	absentees := m.sessionAbsenteesLocked(s)
	if len(attendees) == 0 && len(absentees) == 0 {
		return
	}
	sid := s.SessionID
	if sid == "" {
		sid = "match-" + s.MatchDate
	}
	for i := range m.state.MatchHistory {
		if m.state.MatchHistory[i].MatchDate == s.MatchDate {
			m.state.MatchHistory[i].MatchDay = s.MatchDay
			m.state.MatchHistory[i].Attendees = attendees
			m.state.MatchHistory[i].Absentees = absentees
			return
		}
	}
	m.state.MatchHistory = append(m.state.MatchHistory, MatchRecord{
		SessionID:   sid,
		MatchDay:    s.MatchDay,
		MatchDate:   s.MatchDate,
		Attendees:   attendees,
		Absentees:   absentees,
		CompletedAt: completedAt,
	})
}

// ensureSessionsLocked lazily migrates legacy top-level Active/Previous fields into Sessions[date].
func (m *Manager) ensureSessionsLocked() {
	if m.state.Sessions == nil {
		m.state.Sessions = make(map[string]*MatchSession)
	}
	for _, s := range m.state.Sessions {
		if s != nil {
			initSessionMaps(s)
		}
	}

	if m.state.MatchDate != "" && m.state.Sessions[m.state.MatchDate] == nil {
		sess := &MatchSession{
			SessionID:         m.state.SessionID,
			CallTime:          m.state.CallTime,
			DiemDanhMessageID: m.state.DiemDanhMessageID,
			MatchDay:          m.state.MatchDay,
			MatchDate:         m.state.MatchDate,
			MatchTime:         m.state.MatchTime,
			Confirmed:         m.state.Confirmed,
			ConfirmedBy:       m.state.ConfirmedBy,
			ConfirmedAt:       m.state.ConfirmedAt,
			CourtBooked:       m.state.CourtBooked,
			ReactionsGoing:    make(map[string]string),
			ReactionsNotGoing: make(map[string]string),
			GoingParticipants: make(map[string]Participant),
		}
		if sess.SessionID == "" {
			sess.SessionID = "match-" + sess.MatchDate
		}
		for uid, uname := range m.state.ReactionsGoing {
			sess.ReactionsGoing[uid] = uname
		}
		for uid, uname := range m.state.ReactionsNotGoing {
			sess.ReactionsNotGoing[uid] = uname
		}
		for uid, p := range m.state.GoingParticipants {
			sess.GoingParticipants[uid] = p
		}
		for uid, uname := range sess.ReactionsGoing {
			if _, ok := sess.GoingParticipants[uid]; !ok {
				sess.GoingParticipants[uid] = Participant{UserID: uid, Username: uname, DisplayName: uname, Slots: 1}
			}
		}
		m.state.Sessions[m.state.MatchDate] = sess
	}

	if m.state.PreviousMatchDate != "" && m.state.Sessions[m.state.PreviousMatchDate] == nil {
		prevSess := &MatchSession{
			SessionID:         "match-" + m.state.PreviousMatchDate,
			DiemDanhMessageID: m.state.PreviousDiemDanhMessageID,
			MatchDay:          m.state.PreviousMatchDay,
			MatchDate:         m.state.PreviousMatchDate,
			ReactionsGoing:    make(map[string]string),
			ReactionsNotGoing: make(map[string]string),
			GoingParticipants: make(map[string]Participant),
		}
		for _, p := range m.state.PreviousMatchParticipants {
			if p.UserID == "" {
				continue
			}
			slots := p.Slots
			if slots <= 0 {
				slots = 1
			}
			p.Slots = slots
			prevSess.GoingParticipants[p.UserID] = p
			prevSess.ReactionsGoing[p.UserID] = p.Username
		}
		for uid, uname := range m.state.PreviousReactionsNotGoing {
			prevSess.ReactionsNotGoing[uid] = uname
		}
		m.state.Sessions[m.state.PreviousMatchDate] = prevSess
	}
}

func (m *Manager) sortedSessionsLocked() []*MatchSession {
	list := make([]*MatchSession, 0, len(m.state.Sessions))
	for _, s := range m.state.Sessions {
		if s != nil {
			list = append(list, s)
		}
	}
	sort.Slice(list, func(i, j int) bool {
		ti, oki := m.parseSessionDate(list[i].MatchDate)
		tj, okj := m.parseSessionDate(list[j].MatchDate)
		if oki && okj && !ti.Equal(tj) {
			return ti.Before(tj)
		}
		return list[i].MatchDate < list[j].MatchDate
	})
	return list
}

func (m *Manager) pruneOldSessionsLocked(now time.Time) {
	if len(m.state.Sessions) <= 10 {
		return
	}
	cutoff := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, m.cfg.Timezone).AddDate(0, 0, -14)
	sorted := m.sortedSessionsLocked()
	for _, s := range sorted {
		if len(m.state.Sessions) <= 8 {
			break
		}
		if s.MatchDate == m.state.MatchDate {
			continue
		}
		if t, ok := m.parseSessionDate(s.MatchDate); ok && t.Before(cutoff) {
			m.syncMatchHistoryForSessionLocked(s, now)
			delete(m.state.Sessions, s.MatchDate)
		}
	}
}

// syncLegacyViewsLocked projects the primary active session and secondary previous session
// onto the top-level AttendanceState fields for backward compatibility with tests and state inspection.
func (m *Manager) syncLegacyViewsLocked(preferredActiveDate string) {
	if len(m.state.Sessions) == 0 {
		return
	}

	var active *MatchSession
	if preferredActiveDate != "" {
		active = m.state.Sessions[preferredActiveDate]
	}
	if active == nil && m.state.MatchDate != "" {
		active = m.state.Sessions[m.state.MatchDate]
	}
	if active == nil {
		sorted := m.sortedSessionsLocked()
		if len(sorted) > 0 {
			active = sorted[len(sorted)-1]
		}
	}

	if active != nil {
		initSessionMaps(active)
		m.state.SessionID = active.SessionID
		m.state.CallTime = active.CallTime
		m.state.DiemDanhMessageID = active.DiemDanhMessageID
		m.state.MatchDay = active.MatchDay
		m.state.MatchDate = active.MatchDate
		m.state.MatchTime = active.MatchTime
		m.state.Confirmed = active.Confirmed
		m.state.ConfirmedBy = active.ConfirmedBy
		m.state.ConfirmedAt = active.ConfirmedAt
		m.state.CourtBooked = active.CourtBooked
		m.state.ReactionsGoing = make(map[string]string, len(active.ReactionsGoing))
		for k, v := range active.ReactionsGoing {
			m.state.ReactionsGoing[k] = v
		}
		m.state.ReactionsNotGoing = make(map[string]string, len(active.ReactionsNotGoing))
		for k, v := range active.ReactionsNotGoing {
			m.state.ReactionsNotGoing[k] = v
		}
		m.state.GoingParticipants = make(map[string]Participant, len(active.GoingParticipants))
		for k, v := range active.GoingParticipants {
			m.state.GoingParticipants[k] = v
		}
	}

	var prev *MatchSession
	sorted := m.sortedSessionsLocked()
	for i := len(sorted) - 1; i >= 0; i-- {
		s := sorted[i]
		if active != nil && s.MatchDate == active.MatchDate {
			continue
		}
		prev = s
		break
	}

	if prev != nil {
		m.state.PreviousMatchDate = prev.MatchDate
		m.state.PreviousMatchDay = prev.MatchDay
		m.state.PreviousDiemDanhMessageID = prev.DiemDanhMessageID
		m.state.PreviousMatchParticipants = m.sessionParticipantsLocked(prev)
		m.state.PreviousReactionsNotGoing = make(map[string]string, len(prev.ReactionsNotGoing))
		for k, v := range prev.ReactionsNotGoing {
			m.state.PreviousReactionsNotGoing[k] = v
		}
	}
}

// RecordReaction registers a member reaction (:cong1: or :tru1:) to the matching session's attendance post.
func (m *Manager) RecordReaction(channelID, messageID, userID, username, emoji string, isRemove bool, count int) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.cfg.ChannelID != "" && channelID != m.cfg.ChannelID {
		return
	}

	cleanEmoji := strings.ToLower(strings.Trim(emoji, ":"))
	isGoing := strings.Contains(cleanEmoji, "cong1") || cleanEmoji == "+1" || cleanEmoji == "👍" || cleanEmoji == "7239659508431615752"
	isNotGoing := strings.Contains(cleanEmoji, "tru1") || cleanEmoji == "-1" || cleanEmoji == "👎" || cleanEmoji == "7294564276005201529"
	if !isGoing && !isNotGoing {
		return
	}

	rawUsername := username
	if rawUsername == "" {
		rawUsername = userID
	}
	displayName := m.ResolveDisplayName(userID, rawUsername)
	if displayName == "" {
		displayName = rawUsername
	}

	m.ensureSessionsLocked()

	// Find exact session by DiemDanhMessageID first
	var target *MatchSession
	hasTrackedMsgID := m.state.DiemDanhMessageID != "" || m.state.PreviousDiemDanhMessageID != ""
	for _, s := range m.state.Sessions {
		if s == nil {
			continue
		}
		if s.DiemDanhMessageID != "" {
			hasTrackedMsgID = true
			if messageID != "" && s.DiemDanhMessageID == messageID {
				target = s
				break
			}
		}
	}

	if target == nil && hasTrackedMsgID {
		m.log.Debug("ignoring reaction on unrelated message", "msg_id", messageID, "active_msg_id", m.state.DiemDanhMessageID)
		return
	}

	// Uninitialized/messageID-less fallback (e.g. direct reaction tests before any DiemDanh post)
	if target == nil && m.state.MatchDate != "" {
		target = m.state.Sessions[m.state.MatchDate]
	}

	applyReaction := func(goingMap map[string]Participant, reactionsGoing, reactionsNotGoing map[string]string) int {
		slots := 0
		if isRemove {
			if isGoing {
				delete(reactionsGoing, userID)
				delete(goingMap, userID)
			}
			if isNotGoing {
				delete(reactionsNotGoing, userID)
			}
			return 0
		}
		if isGoing {
			existing, exists := goingMap[userID]
			slots = computeUpdatedSlots(existing.Slots, exists, count)
			goingMap[userID] = Participant{
				UserID:      userID,
				Username:    displayName,
				DisplayName: displayName,
				Slots:       slots,
			}
			reactionsGoing[userID] = displayName
			delete(reactionsNotGoing, userID)
		} else if isNotGoing {
			reactionsNotGoing[userID] = displayName
			delete(reactionsGoing, userID)
			delete(goingMap, userID)
		}
		return slots
	}

	if target != nil {
		initSessionMaps(target)
		slots := applyReaction(target.GoingParticipants, target.ReactionsGoing, target.ReactionsNotGoing)
		if target.MatchDate != m.state.MatchDate {
			m.syncMatchHistoryForSessionLocked(target, time.Now().In(m.cfg.Timezone))
		} else {
			for i := range m.state.MatchHistory {
				if m.state.MatchHistory[i].MatchDate == target.MatchDate {
					m.syncMatchHistoryForSessionLocked(target, time.Now().In(m.cfg.Timezone))
					break
				}
			}
		}
		m.syncLegacyViewsLocked(m.state.MatchDate)
		m.saveStateLocked()
		m.log.Info("recorded sport reaction", "match_date", target.MatchDate, "user", displayName, "emoji", emoji,
			"is_remove", isRemove, "slots", slots, "going_count", len(target.ReactionsGoing),
			"not_going_count", len(target.ReactionsNotGoing), "msg_id", messageID)
		return
	}

	if m.state.ReactionsGoing == nil {
		m.state.ReactionsGoing = make(map[string]string)
	}
	if m.state.ReactionsNotGoing == nil {
		m.state.ReactionsNotGoing = make(map[string]string)
	}
	if m.state.GoingParticipants == nil {
		m.state.GoingParticipants = make(map[string]Participant)
	}
	slots := applyReaction(m.state.GoingParticipants, m.state.ReactionsGoing, m.state.ReactionsNotGoing)
	m.saveStateLocked()
	m.log.Info("recorded sport reaction", "user", displayName, "username", rawUsername, "emoji", emoji, "is_remove", isRemove, "slots", slots,
		"going_count", len(m.state.ReactionsGoing), "not_going_count", len(m.state.ReactionsNotGoing))
}

func computeUpdatedSlots(existingSlots int, exists bool, count int) int {
	if exists {
		if count > existingSlots {
			return count
		}
		if count <= 1 {
			return existingSlots + 1
		}
		return existingSlots
	}
	if count > 1 {
		return count
	}
	return 1
}

// RecordMessage registers user clan nicknames from incoming sport channel messages (chat history is not persisted).
func (m *Manager) RecordMessage(channelID, msgID, userID, username, content string, clanNicks ...string) {
	if channelID != m.cfg.ChannelID {
		return
	}
	if len(clanNicks) > 0 && clanNicks[0] != "" {
		m.RegisterUser(userID, username, clanNicks[0], "")
	}
}

// Run starts the periodic scheduler ticker.
func (m *Manager) Run(ctx context.Context) {
	if !m.cfg.Enabled {
		m.log.Info("badminton manager is disabled")
		return
	}

	m.log.Info("badminton scheduler started",
		"channel", m.cfg.ChannelID, "role", m.cfg.RoleName, "tz", m.cfg.Timezone.String())

	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case t := <-ticker.C:
			m.tick(ctx, t.In(m.cfg.Timezone))
		}
	}
}

func (m *Manager) tick(ctx context.Context, now time.Time) {
	weekday := now.Weekday()
	hour := now.Hour()
	minute := now.Minute()

	// 1. Attendance Check-in Call: Monday, Wednesday, Friday at 09:00 AM
	if (weekday == time.Monday || weekday == time.Wednesday || weekday == time.Friday) && hour == 9 && minute == 0 {
		slotKey := now.Format("2006-01-02_09")
		m.mu.Lock()
		already := m.state.LastDiemDanh == slotKey
		m.mu.Unlock()
		if !already {
			m.mu.Lock()
			m.state.LastDiemDanh = slotKey
			m.saveStateLocked()
			m.mu.Unlock()

			if err := m.TriggerDiemDanh(ctx, now); err != nil {
				m.log.Error("failed to trigger auto diemdanh", "err", err)
			}
		}
	}

	// 2. Match Reminder on confirmed match day:
	// ONLY send reminder if today's match session has been officially confirmed by admin.
	todayStr := now.Format("02/01/2006")
	m.mu.Lock()
	m.ensureSessionsLocked()
	var todaySess *MatchSession
	if s := m.state.Sessions[todayStr]; s != nil && s.Confirmed {
		todaySess = s
	} else if m.state.Confirmed && m.state.MatchDate == todayStr {
		todaySess = &MatchSession{
			MatchDate: m.state.MatchDate,
			MatchDay:  m.state.MatchDay,
			MatchTime: m.state.MatchTime,
			Confirmed: true,
		}
	}
	var confirmed bool
	var mTime string
	if todaySess != nil {
		confirmed = true
		mTime = todaySess.MatchTime
	}
	m.mu.Unlock()

	if confirmed {
		isSat := (weekday == time.Saturday)
		var matchHour, matchMin int
		var foundTime bool
		var matchTimeStr string

		// If match was confirmed with a specific time, use that confirmed time as source of truth
		if mTime != "" {
			if h, mn, ok := parseHourMin(mTime); ok {
				matchHour = h
				matchMin = mn
				foundTime = true
				matchTimeStr = mTime
			}
		}

		remindHour := matchHour - 1
		remindMin := matchMin

		// If time was not explicitly found in messages, set fallback default:
		// - Weekday: remind at 18:00 (1 hour before 19:00)
		// - Sat: remind at 13:00 (1 hour before 14:00)
		if !foundTime {
			if isSat {
				remindHour = 13
				remindMin = 0
				matchTimeStr = "14:00"
			} else {
				remindHour = 18
				remindMin = 0
				matchTimeStr = "19:00 - 19:30"
			}
		}

		if hour == remindHour && minute == remindMin {
			slotKey := now.Format("2006-01-02_reminder")
			m.mu.Lock()
			already := m.state.LastReminder == slotKey
			if !already {
				m.state.LastReminder = slotKey
				m.saveStateLocked()
			}
			m.mu.Unlock()
			if !already {
				m.log.Info("triggering confirmed match reminder based on detected time",
					"detected_time", matchTimeStr, "found", foundTime, "remind_at", fmt.Sprintf("%02d:%02d", remindHour, remindMin))

				if err := m.TriggerReminderForSession(ctx, now, todayStr, matchTimeStr, foundTime); err != nil {
					m.log.Error("failed to trigger auto reminder", "err", err)
				}
			}
		}
	}

	// 3. Monthly Leaderboard: Last day of the month at 20:00
	if now.AddDate(0, 0, 1).Day() == 1 && hour == 20 && minute == 0 {
		monthKey := now.Format("2006-01")
		m.mu.Lock()
		alreadyBXH := m.state.LastBXH == monthKey
		m.mu.Unlock()

		if !alreadyBXH {
			m.mu.Lock()
			m.state.LastBXH = monthKey
			m.saveStateLocked()
			m.mu.Unlock()

			if bxhText, err := m.GetLeaderboardText(now.Format("01/2006"), now); err == nil && bxhText != "" {
				_, _ = m.sendWithRoleMention(ctx, bxhText)
			}
		}
	}
}

func parseHourMin(s string) (hour int, min int, ok bool) {
	s = strings.TrimSpace(s)
	reColon := regexp.MustCompile(`\b([01]?\d|2[0-3]):([0-5][0-9])\b`)
	if m := reColon.FindStringSubmatch(s); len(m) == 3 {
		h, _ := strconv.Atoi(m[1])
		mn, _ := strconv.Atoi(m[2])
		return h, mn, true
	}
	reHM := regexp.MustCompile(`\b(1[0-9]|2[0-3])h([0-5][0-9])\b`)
	if m := reHM.FindStringSubmatch(s); len(m) == 3 {
		h, _ := strconv.Atoi(m[1])
		mn, _ := strconv.Atoi(m[2])
		return h, mn, true
	}
	reH := regexp.MustCompile(`\b(1[0-9]|2[0-3])h\b`)
	if m := reH.FindStringSubmatch(s); len(m) == 2 {
		h, _ := strconv.Atoi(m[1])
		return h, 0, true
	}
	reEveningHM := regexp.MustCompile(`\b([6-9])h([0-5][0-9])\b`)
	if m := reEveningHM.FindStringSubmatch(s); len(m) == 3 {
		h, _ := strconv.Atoi(m[1])
		mn, _ := strconv.Atoi(m[2])
		return h + 12, mn, true
	}
	reEveningH := regexp.MustCompile(`\b([6-9])h\b`)
	if m := reEveningH.FindStringSubmatch(s); len(m) == 2 {
		h, _ := strconv.Atoi(m[1])
		return h + 12, 0, true
	}
	return 0, 0, false
}

// ParseMatchSchedule parses flexible date/time/court strings from user input.
// Supports inputs like "toi nay 19:30", "t4 19:00", "t2 20:00 san 3", "19/11 19:30", etc.
func ParseMatchSchedule(input string, now time.Time, loc *time.Location) (matchDay, matchDate, matchTime, court string, dateSpecified bool, err error) {
	if loc == nil {
		loc = time.Local
	}
	now = now.In(loc)
	input = strings.TrimSpace(input)
	if input == "" {
		mDay, mDate, mTime := NextMatchInfo(now)
		return mDay, mDate, mTime, "", false, nil
	}

	low := strings.ToLower(input)

	// 1. Parse Court info if specified (e.g. "Sân KT1 (đối diện Bệnh viện Mắt Sài Gòn)", "san 3", "sân số 2", "sân ĐH Vinh")
	reCourt := regexp.MustCompile(`(?i)\b(?:sân|san)\b\s*([^,;]+(?:\([^)]*\)[^,;]*)?)`)
	reCourtTimeStrip := regexp.MustCompile(`(?i)\s+(?:(?:lúc|luc|khung\s*giờ|khung\s*gio)\b.*|\b\d{1,2}(?::[0-5]\d|h\d{0,2})\b.*)$`)
	reCourtDateStrip := regexp.MustCompile(`(?i)\s+\b(?:hôm nay|hom nay|tối nay|toi nay|chiều nay|chieu nay|ngày mai|ngay mai|mai|ngày kia|ngay kia|mốt|mot|t[2-7]|cn)\b.*$`)

	if m := reCourt.FindStringSubmatch(input); len(m) >= 2 {
		courtVal := strings.TrimSpace(m[1])
		courtVal = reCourtTimeStrip.ReplaceAllString(courtVal, "")
		courtVal = reCourtDateStrip.ReplaceAllString(courtVal, "")
		courtVal = strings.TrimSpace(courtVal)
		if courtVal != "" {
			if !strings.HasPrefix(strings.ToLower(courtVal), "sân") && !strings.HasPrefix(strings.ToLower(courtVal), "san") {
				court = "Sân " + courtVal
			} else {
				court = courtVal
			}
		}
	}

	// 2. Parse Date
	targetDate := time.Time{}
	dateSpecified = false

	// Check DD/MM or DD/MM/YYYY
	reDate := regexp.MustCompile(`\b(\d{1,2})/(\d{1,2})(?:/(\d{4}))?\b`)
	if m := reDate.FindStringSubmatch(low); len(m) >= 3 {
		d, _ := strconv.Atoi(m[1])
		mo, _ := strconv.Atoi(m[2])
		y := now.Year()
		explicitYear := len(m) > 3 && m[3] != ""
		if explicitYear {
			y, _ = strconv.Atoi(m[3])
		}
		candidate := time.Date(y, time.Month(mo), d, 0, 0, 0, 0, loc)
		if candidate.Day() == d && int(candidate.Month()) == mo {
			// Roll Dec -> Jan forward by 1 year when year isn't explicitly given and date is far in past
			if !explicitYear && now.Sub(candidate) > 180*24*time.Hour {
				nextYearCandidate := time.Date(y+1, time.Month(mo), d, 0, 0, 0, 0, loc)
				if nextYearCandidate.Day() == d && int(nextYearCandidate.Month()) == mo {
					candidate = nextYearCandidate
				}
			}
			targetDate = candidate
			dateSpecified = true
		}
	}

	// Check relative date keywords using word boundaries so e.g. "gmail"/"motion" don't falsely match.
	if !dateSpecified {
		reToday := regexp.MustCompile(`(?i)\b(?:hom nay|hôm nay|toi nay|tối nay|chieu nay|chiều nay)\b`)
		reTomorrow := regexp.MustCompile(`(?i)\b(?:ngay mai|ngày mai|mai)\b`)
		reDayAfter := regexp.MustCompile(`(?i)\b(?:ngay kia|ngày kia|mốt|mot)\b`)
		if reToday.MatchString(low) {
			targetDate = now
			dateSpecified = true
		} else if reTomorrow.MatchString(low) {
			targetDate = now.AddDate(0, 0, 1)
			dateSpecified = true
		} else if reDayAfter.MatchString(low) {
			targetDate = now.AddDate(0, 0, 2)
			dateSpecified = true
		}
	}

	// Check day of week (t2, t3, t4, t5, t6, t7, cn...)
	if !dateSpecified {
		type dayMatcher struct {
			patterns []string
			weekday  time.Weekday
		}
		matchers := []dayMatcher{
			{patterns: []string{"t2", "thứ 2", "thu 2", "thứ hai", "thu hai"}, weekday: time.Monday},
			{patterns: []string{"t3", "thứ 3", "thu 3", "thứ ba", "thu ba"}, weekday: time.Tuesday},
			{patterns: []string{"t4", "thứ 4", "thu 4", "thứ tư", "thu tu"}, weekday: time.Wednesday},
			{patterns: []string{"t5", "thứ 5", "thu 5", "thứ năm", "thu nam"}, weekday: time.Thursday},
			{patterns: []string{"t6", "thứ 6", "thu 6", "thứ sáu", "thu sau"}, weekday: time.Friday},
			{patterns: []string{"t7", "thứ 7", "thu 7", "thứ bảy", "thu bay"}, weekday: time.Saturday},
			{patterns: []string{"cn", "chủ nhật", "chu nhat"}, weekday: time.Sunday},
		}

		for _, dm := range matchers {
			matched := false
			for _, pat := range dm.patterns {
				rePat := regexp.MustCompile(`(?i)(?:^|[\s,.;:!?()\[\]\-])` + regexp.QuoteMeta(pat) + `(?:$|[\s,.;:!?()\[\]\-])`)
				if rePat.MatchString(low) {
					matched = true
					break
				}
			}
			if matched {
				currWeekday := now.Weekday()
				diff := int(dm.weekday - currWeekday)
				if diff < 0 {
					diff += 7
				}
				targetDate = now.AddDate(0, 0, diff)
				dateSpecified = true
				break
			}
		}
	}

	if dateSpecified {
		matchDate = targetDate.Format("02/01/2006")
		matchDay = DayOfWeekVietnamese(targetDate.Weekday())
	} else {
		mDay, mDate, _ := NextMatchInfo(now)
		matchDay = mDay
		matchDate = mDate
	}

	// 3. Parse Time
	isSat := matchDay == "Thứ Bảy"
	reTimeRange := regexp.MustCompile(`(?i)\b(1[2-9]|2[0-2]|[1-9])(?:[:h]([0-5][0-9]))?\s*(?:-|đến|den)\s*(1[2-9]|2[0-2]|[1-9])(?:[:h]([0-5][0-9]))?\b`)
	if m := reTimeRange.FindString(low); m != "" {
		matchTime = strings.TrimSpace(m)
	} else if h, mn, ok := parseHourMin(low); ok {
		matchTime = fmt.Sprintf("%02d:%02d", h, mn)
	} else if dateSpecified {
		if isSat {
			matchTime = "14:00"
		} else {
			matchTime = "19:00 - 19:30"
		}
	}

	return matchDay, matchDate, matchTime, court, dateSpecified, nil
}

// NextMatchInfo returns the match day and time for a check-in call on the given day.
func NextMatchInfo(now time.Time) (matchDay, matchDate, matchTime string) {
	weekday := now.Weekday()
	var targetTime time.Time
	var mTime string

	switch weekday {
	case time.Monday:
		// Điểm danh T2 cho T3 (thường 19:00 - 19:30)
		targetTime = now.AddDate(0, 0, 1)
		matchDay = "Thứ Ba"
		mTime = "19:00 - 19:30"
	case time.Wednesday:
		// Điểm danh T4 cho T5 (thường 19:00 - 19:30)
		targetTime = now.AddDate(0, 0, 1)
		matchDay = "Thứ Năm"
		mTime = "19:00 - 19:30"
	case time.Friday:
		// Điểm danh T6 cho T7 (thường 14:00 chiều)
		targetTime = now.AddDate(0, 0, 1)
		matchDay = "Thứ Bảy"
		mTime = "14:00"
	default:
		// Mặc định ngày mai với đúng tên Thứ trong tuần
		targetTime = now.AddDate(0, 0, 1)
		matchDay = DayOfWeekVietnamese(targetTime.Weekday())
		if targetTime.Weekday() == time.Saturday {
			mTime = "14:00"
		} else {
			mTime = "19:00 - 19:30"
		}
	}

	matchDate = targetTime.Format("02/01/2006")
	return matchDay, matchDate, mTime
}

// DayOfWeekVietnamese converts time.Weekday to Vietnamese name.
func DayOfWeekVietnamese(w time.Weekday) string {
	switch w {
	case time.Monday:
		return "Thứ Hai"
	case time.Tuesday:
		return "Thứ Ba"
	case time.Wednesday:
		return "Thứ Tư"
	case time.Thursday:
		return "Thứ Năm"
	case time.Friday:
		return "Thứ Sáu"
	case time.Saturday:
		return "Thứ Bảy"
	case time.Sunday:
		return "Chủ Nhật"
	default:
		return ""
	}
}

// TriggerDiemDanh sends the default attendance call message to the sport channel.
func (m *Manager) TriggerDiemDanh(ctx context.Context, now time.Time) error {
	matchDay, matchDate, matchTime := NextMatchInfo(now)
	return m.triggerDiemDanhInternal(ctx, now, matchDay, matchDate, matchTime, "")
}

// TriggerDiemDanhWithArgs parses flexible args (e.g. "toi nay 19:30", "t4 19:30 san 3") and sends the attendance call.
func (m *Manager) TriggerDiemDanhWithArgs(ctx context.Context, now time.Time, args string) error {
	now = now.In(m.cfg.Timezone)
	args = strings.TrimSpace(args)
	matchDay, matchDate, matchTime := NextMatchInfo(now)
	court := ""

	if args != "" {
		d, dt, tm, c, dateSpecified, err := ParseMatchSchedule(args, now, m.cfg.Timezone)
		if err == nil {
			if dateSpecified {
				matchDay = d
				matchDate = dt
			}
			if tm != "" {
				matchTime = tm
			}
			if c != "" {
				court = c
			}
		}
	}

	return m.triggerDiemDanhInternal(ctx, now, matchDay, matchDate, matchTime, court)
}

func (m *Manager) triggerDiemDanhInternal(ctx context.Context, now time.Time, matchDay, matchDate, matchTime, court string) error {
	m.mu.Lock()
	m.ensureSessionsLocked()

	// Sync the previous active session into MatchHistory before opening/updating matchDate
	if m.state.MatchDate != "" && m.state.MatchDate != matchDate {
		if prevSess := m.state.Sessions[m.state.MatchDate]; prevSess != nil {
			m.syncMatchHistoryForSessionLocked(prevSess, now)
		}
	}

	sess := &MatchSession{
		SessionID:         fmt.Sprintf("match-%s", matchDate),
		CallTime:          now,
		DiemDanhMessageID: "",
		MatchDay:          matchDay,
		MatchDate:         matchDate,
		MatchTime:         matchTime,
		CourtBooked:       court,
		Confirmed:         false,
		ReactionsGoing:    make(map[string]string),
		ReactionsNotGoing: make(map[string]string),
		GoingParticipants: make(map[string]Participant),
	}
	m.state.Sessions[matchDate] = sess
	m.pruneOldSessionsLocked(now)
	m.syncLegacyViewsLocked(matchDate)
	m.saveStateLocked()
	m.mu.Unlock()

	tag := "@" + m.cfg.RoleName
	courtNotice := ""
	if court != "" {
		courtNotice = fmt.Sprintf(" tại **%s**", court)
	}

	msg := fmt.Sprintf(
		"🏸 **[ĐIỂM DANH CẦU LÔNG - %s (%s)]**\n\n"+
			"Chào cả nhà %s! Lịch đánh cầu lông tiếp theo diễn ra vào **%s (%s)** (khung giờ dự kiến: **%s**)%s.\n\n"+
			"👉 Mọi người vào điểm danh xác nhận tham gia trước **16:00** chiều nay để tiện chốt người và đặt sân nhé! 🔥\n\n"+
			"*(Đi thì react :cong1:, không đi thì react :tru1: vào tin nhắn này nhé!)*\n"+
			"*(Lịch thi đấu sẽ được Quản trị viên (@dai.trinhduc) chốt chính thức bằng lệnh `*confirm`)*",
		strings.ToUpper(matchDay), matchDate, tag, matchDay, matchDate, matchTime, courtNotice,
	)

	msgID, err := m.sendWithRoleMention(ctx, msg)
	if err != nil {
		return err
	}

	if msgID != "" {
		m.mu.Lock()
		m.ensureSessionsLocked()
		if s := m.state.Sessions[matchDate]; s != nil {
			s.DiemDanhMessageID = msgID
		}
		m.syncLegacyViewsLocked(matchDate)
		m.saveStateLocked()
		m.mu.Unlock()

		// Auto-react with :cong1: and :tru1: to seed the buttons for members to click
		if m.sender != nil {
			_ = m.sender.ReactToMessage(ctx, m.cfg.ChannelID, msgID, ":cong1:")
			_ = m.sender.ReactToMessage(ctx, m.cfg.ChannelID, msgID, ":tru1:")
		}
	}

	return nil
}

var (
	reConfirmDateStrip = regexp.MustCompile(`(?i)(?:^|[\s,.;:!?()\[\]\-])(?:\d{1,2}/\d{1,2}(?:/\d{4})?|hôm nay|hom nay|tối nay|toi nay|chiều nay|chieu nay|ngày mai|ngay mai|mai|ngày kia|ngay kia|mốt|mot|thứ hai|thu hai|thứ ba|thu ba|thứ tư|thu tu|thứ năm|thu nam|thứ sáu|thu sau|thứ bảy|thu bay|chủ nhật|chu nhat|thứ\s*[2-7]|thu\s*[2-7]|t[2-7]|cn)(?:$|[\s,.;:!?()\[\]\-])`)
	reConfirmTimeStrip = regexp.MustCompile(`(?i)(?:^|[\s,.;:!?()\[\]\-])(?:1\d|2[0-3]|0?\d)(?::[0-5]\d|h(?:[0-5]\d)?)(?:$|[\s,.;:!?()\[\]\-])`)
	reConfirmFiller    = regexp.MustCompile(`(?i)(?:^|[\s,.;:!?()\[\]\-])(?:khung\s*giờ|khung\s*gio|lúc|luc|tại|tai|vào|vao|giờ|gio|đến|den|ở|nhé|nhe|nha|nhá)(?:$|[\s,.;:!?()\[\]\-])`)
)

// inferCourtFallback extracts a trailing court name (e.g. "Minh Hải", "KT1") when admin omits the "sân" keyword.
func inferCourtFallback(args string) string {
	s := strings.TrimSpace(args)
	if s == "" || strings.Contains(s, "?") {
		return ""
	}
	// Repeat stripping until convergence so adjacent tokens sharing a single space are all removed cleanly.
	for _, re := range []*regexp.Regexp{reConfirmDateStrip, reConfirmTimeStrip, reConfirmFiller} {
		for {
			next := re.ReplaceAllString(s, " ")
			if next == s {
				break
			}
			s = next
		}
	}
	s = strings.Trim(s, " ,.;:-()[]")
	s = strings.Join(strings.Fields(s), " ")
	if s == "" || len([]rune(s)) > 50 {
		return ""
	}
	low := strings.ToLower(s)
	if strings.HasPrefix(low, "sân ") || strings.HasPrefix(low, "san ") {
		return s
	}
	return "Sân " + s
}

// ConfirmMatch confirms the current or custom match schedule without holding locks across I/O.
func (m *Manager) ConfirmMatch(ctx context.Context, userID, username, args string) (string, error) {
	if !m.IsAdmin(userID) {
		return "", fmt.Errorf("bạn không có quyền xác nhận lịch đấu. Chỉ quản trị viên mới có thể chốt lịch")
	}

	now := time.Now().In(m.cfg.Timezone)
	args = strings.TrimSpace(args)

	var parsedDay, parsedDate, parsedTime, parsedCourt string
	var dateSpecified bool
	if args != "" {
		if d, dt, tm, c, spec, err := ParseMatchSchedule(args, now, m.cfg.Timezone); err == nil {
			parsedDay, parsedDate, parsedTime, parsedCourt, dateSpecified = d, dt, tm, c, spec
		}
	}

	m.mu.Lock()
	m.ensureSessionsLocked()
	targetDate := m.state.MatchDate
	if dateSpecified && parsedDate != "" {
		targetDate = parsedDate
	} else if targetDate == "" {
		d, dt, _ := NextMatchInfo(now)
		parsedDay = d
		targetDate = dt
	}

	existingSess := m.state.Sessions[targetDate]
	needAI := args != "" && (m.cfg.OpenAIKey != "" || m.cfg.GeminiKey != "") &&
		(parsedCourt == "" && (existingSess == nil || existingSess.CourtBooked == "") ||
			parsedTime == "" && (existingSess == nil || existingSess.MatchTime == ""))
	m.mu.Unlock()

	var aiCourt, aiTime, aiDate, aiDay string
	if needAI {
		aiCourt, aiTime, aiDate, aiDay = m.callParseAdminConfirmAI(ctx, args, now)
	}

	dispUser := m.ResolveDisplayName(userID, username)
	if dispUser == "" {
		dispUser = username
	}

	m.mu.Lock()
	m.ensureSessionsLocked()

	if !dateSpecified && aiDate != "" {
		targetDate = aiDate
		if aiDay != "" {
			parsedDay = aiDay
		}
	}
	if targetDate == "" {
		mDay, mDate, mTime := NextMatchInfo(now)
		targetDate = mDate
		parsedDay = mDay
		if parsedTime == "" {
			parsedTime = mTime
		}
	}

	sess := m.state.Sessions[targetDate]
	if sess == nil {
		if parsedDay == "" {
			if t, ok := m.parseSessionDate(targetDate); ok {
				parsedDay = DayOfWeekVietnamese(t.Weekday())
			}
		}
		sess = &MatchSession{
			SessionID:         fmt.Sprintf("match-%s", targetDate),
			CallTime:          now,
			MatchDay:          parsedDay,
			MatchDate:         targetDate,
			ReactionsGoing:    make(map[string]string),
			ReactionsNotGoing: make(map[string]string),
			GoingParticipants: make(map[string]Participant),
		}
		// Absorb reactions recorded when MatchDate was still uninitialized ("")
		if m.state.MatchDate == "" {
			for k, v := range m.state.GoingParticipants {
				sess.GoingParticipants[k] = v
			}
			for k, v := range m.state.ReactionsGoing {
				sess.ReactionsGoing[k] = v
			}
			for k, v := range m.state.ReactionsNotGoing {
				sess.ReactionsNotGoing[k] = v
			}
		}
		m.state.Sessions[targetDate] = sess
	}
	initSessionMaps(sess)

	if parsedDay != "" && sess.MatchDay == "" {
		sess.MatchDay = parsedDay
	}
	if parsedTime != "" {
		sess.MatchTime = parsedTime
	} else if aiTime != "" && sess.MatchTime == "" {
		sess.MatchTime = aiTime
	}
	if sess.MatchTime == "" {
		if sess.MatchDay == "Thứ Bảy" {
			sess.MatchTime = "14:00"
		} else {
			sess.MatchTime = "19:00 - 19:30"
		}
	}
	if parsedCourt != "" {
		sess.CourtBooked = parsedCourt
	} else if aiCourt != "" && sess.CourtBooked == "" {
		sess.CourtBooked = aiCourt
	} else if fallbackCourt := inferCourtFallback(args); fallbackCourt != "" && sess.CourtBooked == "" {
		sess.CourtBooked = fallbackCourt
	}

	sess.Confirmed = true
	sess.Canceled = false
	sess.ConfirmedBy = dispUser
	sess.ConfirmedAt = &now

	m.syncLegacyViewsLocked(targetDate)
	m.saveStateLocked()

	participants := m.sessionParticipantsLocked(sess)
	goingCount := len(participants)
	totalSlots := 0
	for _, p := range participants {
		totalSlots += p.Slots
	}
	goingText := fmt.Sprintf("%d người", goingCount)
	if totalSlots > goingCount {
		goingText = fmt.Sprintf("%d người - %d slot", goingCount, totalSlots)
	}
	courtStr := sess.CourtBooked
	if courtStr == "" {
		courtStr = "Sẽ cập nhật trước giờ đánh"
	}
	mDay := sess.MatchDay
	mDate := sess.MatchDate
	mTime := sess.MatchTime
	m.mu.Unlock()

	tag := "@" + m.cfg.RoleName
	msg := fmt.Sprintf(
		"🏸 **[ĐÃ XÁC NHẬN LỊCH ĐÁNH CẦU - %s (%s)]** ✅\n\n"+
			"Quản trị viên @%s đã **chốt lịch chính thức** cho %s:\n"+
			"• 📅 **Ngày:** **%s (%s)**\n"+
			"• ⏰ **Giờ:** **%s**\n"+
			"• 🏟️ **Sân:** %s\n"+
			"• 👥 **Số người tham gia hiện tại:** %s\n\n"+
			"👉 Bot sẽ gửi thông báo nhắc trước **1 tiếng** cho mọi người chuẩn bị đồ nhé! 🔥",
		strings.ToUpper(mDay), mDate,
		dispUser, tag,
		mDay, mDate,
		mTime,
		courtStr,
		goingText,
	)

	_, err := m.sendWithRoleMention(ctx, msg)
	return msg, err
}

// CancelMatch cancels the target match schedule (supports optional date arg like "t7" or "hom nay").
func (m *Manager) CancelMatch(ctx context.Context, userID, username string, args ...string) (string, error) {
	if !m.IsAdmin(userID) {
		return "", fmt.Errorf("bạn không có quyền hủy lịch thi đấu. Chỉ quản trị viên mới có thể hủy lịch")
	}

	dispUser := m.ResolveDisplayName(userID, username)
	if dispUser == "" {
		dispUser = username
	}

	arg := ""
	if len(args) > 0 {
		arg = strings.TrimSpace(args[0])
	}
	now := time.Now().In(m.cfg.Timezone)
	todayStr := now.Format("02/01/2006")

	m.mu.Lock()
	m.ensureSessionsLocked()

	var target *MatchSession
	if arg != "" {
		d, dt, _, _, spec, err := ParseMatchSchedule(arg, now, m.cfg.Timezone)
		if err == nil && spec {
			target = m.state.Sessions[dt]
			if target == nil {
				m.mu.Unlock()
				return "", fmt.Errorf("không tìm thấy buổi đánh ngày %s (%s) để hủy", d, dt)
			}
		}
	}
	if target == nil {
		if s := m.state.Sessions[todayStr]; s != nil && s.Confirmed {
			target = s
		} else if s := m.state.Sessions[m.state.MatchDate]; s != nil && s.Confirmed {
			target = s
		} else {
			sorted := m.sortedSessionsLocked()
			for i := len(sorted) - 1; i >= 0; i-- {
				if sorted[i].Confirmed {
					target = sorted[i]
					break
				}
			}
			if target == nil && m.state.MatchDate != "" {
				target = m.state.Sessions[m.state.MatchDate]
			}
		}
	}

	var day, date string
	if target != nil {
		target.Confirmed = false
		target.Canceled = true
		target.ConfirmedBy = ""
		target.ConfirmedAt = nil
		target.CourtBooked = ""
		day = target.MatchDay
		date = target.MatchDate
		m.removeMatchHistoryByDateLocked(date)
		m.syncLegacyViewsLocked(target.MatchDate)
	} else {
		day = m.state.MatchDay
		date = m.state.MatchDate
		m.state.Confirmed = false
		m.state.ConfirmedBy = ""
		m.state.ConfirmedAt = nil
		m.state.CourtBooked = ""
		m.removeMatchHistoryByDateLocked(date)
	}
	m.saveStateLocked()
	m.mu.Unlock()

	tag := "@" + m.cfg.RoleName
	msg := fmt.Sprintf(
		"📢 **[THÔNG BÁO HỦY LỊCH ĐÁNH CẦU - %s (%s)]** ❌\n\n"+
			"Chào %s, Quản trị viên @%s đã **hủy buổi đánh cầu** ngày %s (%s).\n"+
			"Bot sẽ không gửi tin nhắc lịch cho buổi này nữa.",
		strings.ToUpper(day), date,
		tag, dispUser, day, date,
	)

	_, err := m.sendWithRoleMention(ctx, msg)
	return msg, err
}

// TriggerReminder compiles summary of attendance and sends a 1-hour pre-match reminder.
func (m *Manager) TriggerReminder(ctx context.Context, now time.Time) error {
	now = now.In(m.cfg.Timezone)
	todayStr := now.Format("02/01/2006")

	m.mu.Lock()
	m.ensureSessionsLocked()
	targetDate := m.state.MatchDate
	var target *MatchSession
	if s := m.state.Sessions[todayStr]; s != nil {
		target = s
		targetDate = todayStr
	} else if targetDate != "" {
		target = m.state.Sessions[targetDate]
	}

	confirmed := m.state.Confirmed
	mTime := m.state.MatchTime
	mDay := m.state.MatchDay
	if target != nil {
		confirmed = target.Confirmed
		mTime = target.MatchTime
		mDay = target.MatchDay
	}
	m.mu.Unlock()

	detectedTime := mTime
	foundTime := false
	if confirmed && mTime != "" {
		foundTime = true
	} else if detectedTime == "" {
		if mDay == "Thứ Bảy" {
			detectedTime = "14:00"
		} else {
			detectedTime = "19:00 - 19:30"
		}
	}

	return m.TriggerReminderForSession(ctx, now, targetDate, detectedTime, foundTime)
}

// TriggerReminderWithTime sends the reminder for the active match using the detected match time.
func (m *Manager) TriggerReminderWithTime(ctx context.Context, now time.Time, matchTimeStr string, isExplicitTime bool) error {
	m.mu.Lock()
	targetDate := m.state.MatchDate
	m.mu.Unlock()
	return m.TriggerReminderForSession(ctx, now, targetDate, matchTimeStr, isExplicitTime)
}

// TriggerReminderForSession sends the reminder for a specific match date session.
func (m *Manager) TriggerReminderForSession(ctx context.Context, now time.Time, targetDate string, matchTimeStr string, isExplicitTime bool) error {
	m.mu.Lock()
	m.ensureSessionsLocked()
	var sess *MatchSession
	if targetDate != "" {
		sess = m.state.Sessions[targetDate]
	}
	if sess == nil && m.state.MatchDate != "" {
		sess = m.state.Sessions[m.state.MatchDate]
	}

	matchDay := m.state.MatchDay
	matchDate := m.state.MatchDate
	courtBooked := m.state.CourtBooked
	if sess != nil {
		matchDay = sess.MatchDay
		matchDate = sess.MatchDate
		courtBooked = sess.CourtBooked
	}
	summary := m.summarizeSessionLocked(sess)
	m.mu.Unlock()

	if matchDay == "" {
		matchDay = "Hôm nay"
		matchDate = now.Format("02/01/2006")
	}

	tag := "@" + m.cfg.RoleName

	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("🏸 **[NHẮC LỊCH ĐÁNH CẦU - %s (%s)]**\n\n", strings.ToUpper(matchDay), matchDate))

	if isExplicitTime {
		sb.WriteString(fmt.Sprintf("Chào %s, còn **1 tiếng** nữa là đến giờ quật cầu rồi (⏰ **%s** hôm nay)! 🏸\n\n", tag, matchTimeStr))
	} else {
		sb.WriteString(fmt.Sprintf("Chào %s, chuẩn bị đồ đạc nào, còn **1 tiếng** nữa là đến giờ đánh cầu dự kiến (⏰ **%s**)! 🏸\n\n", tag, matchTimeStr))
	}

	sb.WriteString("📋 **TỔNG KẾT TÌNH HÌNH ĐIỂM DANH & ĐẶT SÂN:**\n")

	// Format attendance strictly from reactions
	if len(summary.Going) > 0 {
		slotText := fmt.Sprintf("%d người", len(summary.Going))
		if summary.TotalSlots > len(summary.Going) {
			slotText = fmt.Sprintf("%d người - %d slot", len(summary.Going), summary.TotalSlots)
		}
		sb.WriteString(fmt.Sprintf("• ✅ **Tham gia (%s):** %s\n", slotText, strings.Join(summary.Going, ", ")))
	} else {
		sb.WriteString("• ✅ **Tham gia:** Chưa có ai điểm danh trên nhóm (react :cong1: để tham gia nhé!)\n")
	}

	if len(summary.NotGoing) > 0 {
		sb.WriteString(fmt.Sprintf("• ❌ **Vắng mặt (%d người):** %s\n", len(summary.NotGoing), strings.Join(summary.NotGoing, ", ")))
	}

	court := strings.TrimSpace(courtBooked)
	if court == "" {
		court = strings.TrimSpace(summary.CourtInfo)
	}
	if court != "" && !strings.EqualFold(court, "Chưa có thông tin sân") {
		sb.WriteString(fmt.Sprintf("• 🏟️ **Sân bãi:** %s\n", court))
	} else {
		sb.WriteString("• 🏟️ **Sân bãi:** Chưa thấy thông tin chốt sân trên nhóm (anh em kiểm tra/đặt sân nhé!)\n")
	}

	if isExplicitTime {
		sb.WriteString(fmt.Sprintf("• ⏰ **Giờ đánh đã đặt:** %s (nhắc trước 1 tiếng)\n", matchTimeStr))
	} else {
		sb.WriteString(fmt.Sprintf("• ⏰ **Giờ đánh dự kiến:** %s (vui lòng kiểm tra lại giờ sân đã đặt)\n", matchTimeStr))
	}

	if len(summary.Notes) > 0 {
		sb.WriteString(fmt.Sprintf("• 💬 **Ghi chú:** %s\n", strings.Join(summary.Notes, " | ")))
	}

	sb.WriteString("\nChúc anh em một buổi giao lưu quật cầu thật cháy và nhiều tiếng cười! 🔥💪")

	_, err := m.sendWithRoleMention(ctx, sb.String())
	return err
}

func (m *Manager) summarizeSessionLocked(sess *MatchSession) SummaryResult {
	var going []string
	totalSlots := 0
	var notGoing []string
	var isConfirmed bool
	var confirmedCourt string

	if sess != nil {
		for _, p := range m.sessionParticipantsLocked(sess) {
			if p.Slots > 1 {
				going = append(going, fmt.Sprintf("%s (%d slot)", p.Username, p.Slots))
			} else {
				going = append(going, p.Username)
			}
			totalSlots += p.Slots
		}
		notGoing = m.sessionAbsenteesLocked(sess)
		isConfirmed = sess.Confirmed
		confirmedCourt = strings.TrimSpace(sess.CourtBooked)
	} else {
		if len(m.state.GoingParticipants) > 0 {
			for _, p := range m.state.GoingParticipants {
				disp := m.ResolveDisplayName(p.UserID, p.Username)
				if disp == "" {
					disp = m.ResolveDisplayName(p.UserID, p.DisplayName)
				}
				if disp == "" {
					disp = p.Username
				}
				if disp == "" {
					disp = p.UserID
				}
				if p.Slots > 1 {
					going = append(going, fmt.Sprintf("%s (%d slot)", disp, p.Slots))
				} else {
					going = append(going, disp)
				}
				totalSlots += p.Slots
			}
		} else {
			for uid, uname := range m.state.ReactionsGoing {
				disp := m.ResolveDisplayName(uid, uname)
				if disp == "" {
					disp = uname
				}
				if disp == "" {
					disp = uid
				}
				going = append(going, disp)
				totalSlots++
			}
		}
		for uid, uname := range m.state.ReactionsNotGoing {
			disp := m.ResolveDisplayName(uid, uname)
			if disp == "" {
				disp = uname
			}
			if disp == "" {
				disp = uid
			}
			notGoing = append(notGoing, disp)
		}
		isConfirmed = m.state.Confirmed
		confirmedCourt = strings.TrimSpace(m.state.CourtBooked)
		sort.Strings(going)
		sort.Strings(notGoing)
	}

	courtInfo := confirmedCourt
	if courtInfo == "" {
		if isConfirmed {
			courtInfo = "Sẽ cập nhật trước giờ đánh"
		} else {
			courtInfo = "Chưa có thông tin sân"
		}
	}
	return SummaryResult{
		Going:      going,
		TotalSlots: totalSlots,
		NotGoing:   notGoing,
		CourtInfo:  courtInfo,
	}
}

// SummarizeMessages gathers attendance strictly from reactions and confirmed court info.
func (m *Manager) SummarizeMessages(ctx context.Context) SummaryResult {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ensureSessionsLocked()
	var sess *MatchSession
	if m.state.MatchDate != "" {
		sess = m.state.Sessions[m.state.MatchDate]
	}
	return m.summarizeSessionLocked(sess)
}

func parseAIConfirmJSON(rawContent string) (court, matchTime, matchDate string, err error) {
	rawContent = strings.TrimSpace(rawContent)
	rawContent = strings.TrimPrefix(rawContent, "```json")
	rawContent = strings.TrimPrefix(rawContent, "```")
	rawContent = strings.TrimSuffix(rawContent, "```")
	rawContent = strings.TrimSpace(rawContent)

	var res struct {
		Court string `json:"court"`
		Time  string `json:"time"`
		Date  string `json:"date"`
	}
	if err := json.Unmarshal([]byte(rawContent), &res); err != nil {
		return "", "", "", fmt.Errorf("failed to parse json %q: %w", rawContent, err)
	}

	court = strings.TrimSpace(res.Court)
	if court != "" && !strings.HasPrefix(strings.ToLower(court), "sân") && !strings.HasPrefix(strings.ToLower(court), "san") {
		court = "Sân " + court
	}
	matchTime = strings.TrimSpace(res.Time)
	matchDate = strings.TrimSpace(res.Date)
	return court, matchTime, matchDate, nil
}

// callParseAdminConfirmAI uses OpenAI or Gemini to extract court, time, and date from admin's confirm message.
func (m *Manager) callParseAdminConfirmAI(ctx context.Context, adminText string, now time.Time) (court, matchTime, matchDate, matchDay string) {
	if strings.TrimSpace(adminText) == "" {
		return "", "", "", ""
	}

	// 1. Try OpenAI if configured
	if m.cfg.OpenAIKey != "" {
		c, tm, dt, err := m.callOpenAIConfirmParser(ctx, adminText, now)
		if err == nil && (c != "" || tm != "" || dt != "") {
			court, matchTime, matchDate = c, tm, dt
		} else if err != nil {
			m.log.Warn("openai confirm parser failed", "err", err)
		}
	}

	// 2. Fallback to Gemini if configured
	if (court == "" && matchTime == "") && m.cfg.GeminiKey != "" {
		c, tm, dt, err := m.callGeminiConfirmParser(ctx, adminText, now)
		if err == nil && (c != "" || tm != "" || dt != "") {
			court, matchTime, matchDate = c, tm, dt
		} else if err != nil {
			m.log.Warn("gemini confirm parser failed", "err", err)
		}
	}

	if matchDate != "" {
		if t, err := time.ParseInLocation("02/01/2006", matchDate, m.cfg.Timezone); err == nil {
			matchDay = DayOfWeekVietnamese(t.Weekday())
		}
	}

	return court, matchTime, matchDate, matchDay
}

func (m *Manager) callOpenAIConfirmParser(ctx context.Context, adminText string, now time.Time) (court, matchTime, matchDate string, err error) {
	baseURL := m.cfg.OpenAIBaseURL
	if baseURL == "" {
		baseURL = "https://llm.mrdnd.dev/v1"
	}
	endpoint := strings.TrimRight(baseURL, "/") + "/chat/completions"

	model := m.cfg.OpenAIModel
	if model == "" {
		model = "gpt-4o-mini"
	}

	systemPrompt := fmt.Sprintf(
		"Bạn là trợ lý cho câu lạc bộ cầu lông Vinh-CL. Nhiệm vụ của bạn là đọc nội dung lệnh xác nhận chốt lịch thi đấu từ quản trị viên và trích xuất thông tin dưới dạng JSON.\n"+
			"Hôm nay là: %s (%s).\n"+
			"QUY TẮC TRÍCH XUẤT:\n"+
			"1. court: Tên sân bãi hoặc địa chỉ sân (ví dụ: 'Sân KT1 (đối diện Bệnh viện Mắt Sài Gòn)', 'Sân 3', 'Sân Minh Hải'). Nếu không có sân để chuỗi rỗng \"\".\n"+
			"2. time: Khung giờ hoặc giờ đánh (ví dụ: '19:00 - 21:30', '19:30', '18:00'). Nếu không có để chuỗi rỗng \"\".\n"+
			"3. date: Ngày thi đấu định dạng DD/MM/YYYY (dựa trên ngày hôm nay %s nếu là tối nay, ngày mai, thứ trong tuần...). Nếu không có để chuỗi rỗng \"\".\n"+
			"Trả về DUY NHẤT một JSON hợp lệ dạng: {\"court\":\"...\",\"time\":\"...\",\"date\":\"...\"}",
		now.Format("02/01/2006"), DayOfWeekVietnamese(now.Weekday()), now.Format("02/01/2006"),
	)

	payload := map[string]any{
		"model": model,
		"messages": []map[string]string{
			{
				"role":    "system",
				"content": systemPrompt,
			},
			{
				"role":    "user",
				"content": adminText,
			},
		},
		"temperature": 0.1,
	}

	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return "", "", "", err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(bodyBytes))
	if err != nil {
		return "", "", "", err
	}
	req.Header.Set("Content-Type", "application/json")
	if m.cfg.OpenAIKey != "" {
		req.Header.Set("Authorization", "Bearer "+m.cfg.OpenAIKey)
	}

	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return "", "", "", err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		return "", "", "", fmt.Errorf("openai api HTTP %d: %s", resp.StatusCode, string(b))
	}

	var openAIResp struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}

	if err := json.NewDecoder(resp.Body).Decode(&openAIResp); err != nil {
		return "", "", "", err
	}

	if len(openAIResp.Choices) == 0 {
		return "", "", "", fmt.Errorf("empty openai choices response")
	}

	return parseAIConfirmJSON(openAIResp.Choices[0].Message.Content)
}

func (m *Manager) callGeminiConfirmParser(ctx context.Context, adminText string, now time.Time) (court, matchTime, matchDate string, err error) {
	prompt := fmt.Sprintf(
		"Bạn là trợ lý cho câu lạc bộ cầu lông Vinh-CL. Nhiệm vụ của bạn là đọc nội dung lệnh xác nhận chốt lịch thi đấu từ quản trị viên và trích xuất thông tin dưới dạng JSON.\n"+
			"Hôm nay là: %s (%s).\n"+
			"QUY TẮC TRÍCH XUẤT:\n"+
			"1. court: Tên sân bãi hoặc địa chỉ sân (ví dụ: 'Sân KT1 (đối diện Bệnh viện Mắt Sài Gòn)', 'Sân 3', 'Sân Minh Hải'). Nếu không có sân để chuỗi rỗng \"\".\n"+
			"2. time: Khung giờ hoặc giờ đánh (ví dụ: '19:00 - 21:30', '19:30', '18:00'). Nếu không có để chuỗi rỗng \"\".\n"+
			"3. date: Ngày thi đấu định dạng DD/MM/YYYY (dựa trên ngày hôm nay %s nếu là tối nay, ngày mai, thứ trong tuần...). Nếu không có để chuỗi rỗng \"\".\n"+
			"Nội dung lệnh của quản trị viên: %s\n\n"+
			"Trả về DUY NHẤT một JSON hợp lệ dạng: {\"court\":\"...\",\"time\":\"...\",\"date\":\"...\"}",
		now.Format("02/01/2006"), DayOfWeekVietnamese(now.Weekday()), now.Format("02/01/2006"), adminText,
	)

	payload := map[string]any{
		"contents": []map[string]any{
			{
				"parts": []map[string]string{
					{"text": prompt},
				},
			},
		},
	}

	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return "", "", "", err
	}

	url := fmt.Sprintf("https://generativelanguage.googleapis.com/v1beta/models/gemini-1.5-flash:generateContent?key=%s", m.cfg.GeminiKey)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(bodyBytes))
	if err != nil {
		return "", "", "", err
	}
	req.Header.Set("Content-Type", "application/json")

	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return "", "", "", err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		return "", "", "", fmt.Errorf("gemini api HTTP %d: %s", resp.StatusCode, string(b))
	}

	var geminiResp struct {
		Candidates []struct {
			Content struct {
				Parts []struct {
					Text string `json:"text"`
				} `json:"parts"`
			} `json:"content"`
		} `json:"candidates"`
	}

	if err := json.NewDecoder(resp.Body).Decode(&geminiResp); err != nil {
		return "", "", "", err
	}

	if len(geminiResp.Candidates) == 0 || len(geminiResp.Candidates[0].Content.Parts) == 0 {
		return "", "", "", fmt.Errorf("empty gemini response")
	}

	return parseAIConfirmJSON(geminiResp.Candidates[0].Content.Parts[0].Text)
}

func (m *Manager) sendWithRoleMention(ctx context.Context, text string) (string, error) {
	if m.sender == nil {
		m.log.Warn("no message sender configured for sport manager")
		return "", nil
	}

	var opts *mezon.SendOptions
	tag := "@" + m.cfg.RoleName
	s, e, ok := mezon.MentionSpan(text, tag)
	if ok && m.cfg.RoleID != "" {
		opts = &mezon.SendOptions{
			Mentions: []mezon.Mention{
				{
					RoleID:   m.cfg.RoleID,
					Rolename: m.cfg.RoleName,
					S:        s,
					E:        e,
				},
			},
		}
	}

	return m.sender.SendToChannel(ctx, m.cfg.ChannelID, text, opts)
}

// GetSummary returns the current summary (used for interactive *summary command).
func (m *Manager) GetSummary(ctx context.Context) string {
	return m.GetSummaryWithArgs(ctx, "")
}

// GetSummaryWithArgs returns the summary, optionally filtering by date keywords (e.g. "hom nay", "t6", "t7", "prev").
func (m *Manager) GetSummaryWithArgs(ctx context.Context, args string) string {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.ensureSessionsLocked()
	now := time.Now().In(m.cfg.Timezone)
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, m.cfg.Timezone)
	lowArgs := strings.ToLower(strings.TrimSpace(args))

	// Fallback for fresh state with unattached reactions and no MatchDate
	if len(m.state.Sessions) == 0 {
		summary := m.summarizeSessionLocked(nil)
		return m.formatSessionSummaryFromParts(m.state.Confirmed, m.state.ConfirmedBy, m.state.MatchDay, m.state.MatchDate, m.state.MatchTime, m.state.CourtBooked, summary, false)
	}

	sorted := m.sortedSessionsLocked()
	activeDate := m.state.MatchDate

	wantPrev := strings.Contains(lowArgs, "prev") || strings.Contains(lowArgs, "truoc") || strings.Contains(lowArgs, "trước")
	if wantPrev {
		for i := len(sorted) - 1; i >= 0; i-- {
			s := sorted[i]
			if t, ok := m.parseSessionDate(s.MatchDate); ok && t.After(today) {
				continue
			}
			if s.MatchDate != activeDate || len(sorted) == 1 {
				return m.formatSessionSummaryLocked(s, s.MatchDate != activeDate)
			}
		}
	}

	if lowArgs != "" {
		_, targetDate, _, _, dateSpecified, err := ParseMatchSchedule(args, now, m.cfg.Timezone)
		if err == nil && dateSpecified {
			if s := m.state.Sessions[targetDate]; s != nil {
				return m.formatSessionSummaryLocked(s, s.MatchDate != activeDate)
			}
		}
		if strings.Contains(lowArgs, "next") || strings.Contains(lowArgs, "tiep theo") || strings.Contains(lowArgs, "tiếp theo") {
			for _, s := range sorted {
				if t, ok := m.parseSessionDate(s.MatchDate); ok && t.After(today) {
					return m.formatSessionSummaryLocked(s, s.MatchDate != activeDate)
				}
			}
		}
	}

	// Default (args == ""): display all today and upcoming sessions sorted chronologically
	var upcoming []string
	for _, s := range sorted {
		if t, ok := m.parseSessionDate(s.MatchDate); ok && !t.Before(today) {
			upcoming = append(upcoming, m.formatSessionSummaryLocked(s, s.MatchDate != activeDate))
		}
	}
	if len(upcoming) > 0 {
		return strings.Join(upcoming, "\n---\n")
	}

	// If all sessions are in the past, show the most recent one
	latest := sorted[len(sorted)-1]
	return m.formatSessionSummaryLocked(latest, latest.MatchDate != activeDate)
}

func (m *Manager) formatSessionSummaryLocked(s *MatchSession, usePlusFormat bool) string {
	participants := m.sessionParticipantsLocked(s)
	var going []string
	totalSlots := 0
	for _, p := range participants {
		disp := p.Username
		if p.Slots > 1 {
			if usePlusFormat && !s.Confirmed {
				disp = fmt.Sprintf("%s (+%d)", disp, p.Slots-1)
			} else {
				disp = fmt.Sprintf("%s (%d slot)", disp, p.Slots)
			}
		}
		going = append(going, disp)
		totalSlots += p.Slots
	}
	sort.Strings(going)
	notGoing := m.sessionAbsenteesLocked(s)

	courtInfo := strings.TrimSpace(s.CourtBooked)
	if courtInfo == "" {
		if s.Confirmed {
			courtInfo = "Sẽ cập nhật trước giờ đánh"
		} else {
			courtInfo = "Chưa có thông tin sân"
		}
	}
	sum := SummaryResult{
		Going:      going,
		TotalSlots: totalSlots,
		NotGoing:   notGoing,
		CourtInfo:  courtInfo,
	}
	return m.formatSessionSummaryFromParts(s.Confirmed, s.ConfirmedBy, s.MatchDay, s.MatchDate, s.MatchTime, s.CourtBooked, sum, usePlusFormat && !s.Confirmed)
}

func (m *Manager) formatSessionSummaryFromParts(confirmed bool, confirmedBy, matchDay, matchDate, matchTime, courtBooked string, summary SummaryResult, compactPrevious bool) string {
	var sb strings.Builder
	if compactPrevious {
		dayUpper := strings.ToUpper(matchDay)
		if dayUpper == "" {
			dayUpper = "HÔM NAY"
		}
		sb.WriteString(fmt.Sprintf("📋 **TÌNH HÌNH ĐIỂM DANH - %s", dayUpper))
		if matchDate != "" {
			sb.WriteString(fmt.Sprintf(" (%s)", matchDate))
		}
		sb.WriteString(":**\n")
	} else {
		sb.WriteString("📋 **TÌNH HÌNH ĐIỂM DANH HIỆN TẠI")
		if matchDay != "" && matchDate != "" {
			sb.WriteString(fmt.Sprintf(" - %s (%s)", strings.ToUpper(matchDay), matchDate))
		}
		sb.WriteString(":**\n")

		if confirmed {
			byStr := ""
			if confirmedBy != "" {
				byStr = fmt.Sprintf(" bởi @%s", confirmedBy)
			}
			sb.WriteString(fmt.Sprintf("• 🟢 **Trạng thái:** **ĐÃ CHỐT LỊCH CHÍNH THỨC**%s ✅\n", byStr))
			if matchTime != "" {
				sb.WriteString(fmt.Sprintf("• ⏰ **Giờ đánh:** %s\n", matchTime))
			}
		} else {
			sb.WriteString("• 🟡 **Trạng thái:** **CHƯA CHỐT LỊCH** (Chờ Quản trị viên gõ `*confirm` để chốt) ⏳\n")
			if matchTime != "" {
				sb.WriteString(fmt.Sprintf("• ⏰ **Giờ dự kiến:** %s\n", matchTime))
			}
		}
	}

	if len(summary.Going) > 0 {
		slotText := fmt.Sprintf("%d người", len(summary.Going))
		if summary.TotalSlots > len(summary.Going) {
			slotText = fmt.Sprintf("%d người - %d slot", len(summary.Going), summary.TotalSlots)
		}
		sb.WriteString(fmt.Sprintf("• ✅ **Tham gia (%s):** %s\n", slotText, strings.Join(summary.Going, ", ")))
	} else if compactPrevious {
		sb.WriteString("• ✅ **Tham gia:** Chưa có ai điểm danh\n")
	} else {
		sb.WriteString("• ✅ **Tham gia:** Chưa có ai điểm danh (react :cong1: để tham gia nhé!)\n")
	}

	if len(summary.NotGoing) > 0 {
		sb.WriteString(fmt.Sprintf("• ❌ **Vắng mặt (%d người):** %s\n", len(summary.NotGoing), strings.Join(summary.NotGoing, ", ")))
	}

	court := strings.TrimSpace(courtBooked)
	if court == "" {
		court = strings.TrimSpace(summary.CourtInfo)
	}
	if court != "" && !strings.EqualFold(court, "Chưa có thông tin sân") {
		sb.WriteString(fmt.Sprintf("• 🏟️ **Sân:** %s\n", court))
	} else if !compactPrevious {
		if confirmed {
			sb.WriteString("• 🏟️ **Sân:** Sẽ cập nhật trước giờ đánh\n")
		} else {
			sb.WriteString("• 🏟️ **Sân:** Chưa có thông tin sân\n")
		}
	}

	return sb.String()
}

// GetPaymentQR returns the active payment QR image URL.
func (m *Manager) GetPaymentQR() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.state.CustomPaymentQR != "" {
		return m.state.CustomPaymentQR
	}
	return m.cfg.PaymentQR
}

// SetPaymentQR updates the custom payment QR code URL.
func (m *Manager) SetPaymentQR(url string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.state.CustomPaymentQR = strings.TrimSpace(url)
	m.saveStateLocked()
}

var reTwoSlots = regexp.MustCompile(`(?i)(\+2|2\s*slot|2\s*vé|2\s*ve|2\s*người|2\s*nguoi)`)

// GetParticipantsForMoney returns the target match day, date, and participants list for bill splitting.
func (m *Manager) GetParticipantsForMoney() (matchDay string, matchDate string, participants []Participant) {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.ensureSessionsLocked()
	now := time.Now().In(m.cfg.Timezone)
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, m.cfg.Timezone)

	if len(m.state.Sessions) > 0 {
		sorted := m.sortedSessionsLocked()
		// 1. Prefer most recent session <= today that has participants
		for i := len(sorted) - 1; i >= 0; i-- {
			s := sorted[i]
			if t, ok := m.parseSessionDate(s.MatchDate); ok && !t.After(today) {
				if parts := m.sessionParticipantsLocked(s); len(parts) > 0 {
					return s.MatchDay, s.MatchDate, parts
				}
			}
		}
		// 2. Fallback to active session if it has participants (e.g. single upcoming session)
		if s := m.state.Sessions[m.state.MatchDate]; s != nil {
			if parts := m.sessionParticipantsLocked(s); len(parts) > 0 {
				return s.MatchDay, s.MatchDate, parts
			}
		}
		// 3. Fallback to any other session with participants
		for i := len(sorted) - 1; i >= 0; i-- {
			s := sorted[i]
			if parts := m.sessionParticipantsLocked(s); len(parts) > 0 {
				return s.MatchDay, s.MatchDate, parts
			}
		}
		return m.state.MatchDay, m.state.MatchDate, nil
	}

	// Uninitialized fallback (no MatchDate set yet)
	var current []Participant
	for _, p := range m.state.GoingParticipants {
		current = append(current, p)
	}
	if len(current) == 0 {
		for uid, name := range m.state.ReactionsGoing {
			current = append(current, Participant{UserID: uid, Username: name, Slots: 1})
		}
	}
	if len(current) > 0 {
		sort.Slice(current, func(i, j int) bool {
			return current[i].Username < current[j].Username
		})
		return m.state.MatchDay, m.state.MatchDate, current
	}
	return m.state.MatchDay, m.state.MatchDate, nil
}

// resolveCustomBillMatch picks the target match day/date when custom @user participants are passed.
func (m *Manager) resolveCustomBillMatch() (string, string) {
	now := time.Now().In(m.cfg.Timezone)
	todayStart := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, m.cfg.Timezone)

	m.mu.Lock()
	defer m.mu.Unlock()

	m.ensureSessionsLocked()
	sorted := m.sortedSessionsLocked()

	// Prefer the most recent session on or before today
	for i := len(sorted) - 1; i >= 0; i-- {
		s := sorted[i]
		if t, ok := m.parseSessionDate(s.MatchDate); ok && !t.After(todayStart) {
			return s.MatchDay, s.MatchDate
		}
	}
	if m.state.MatchDate != "" {
		return m.state.MatchDay, m.state.MatchDate
	}
	if len(sorted) > 0 {
		s := sorted[len(sorted)-1]
		return s.MatchDay, s.MatchDate
	}
	return DayOfWeekVietnamese(now.Weekday()), now.Format("02/01/2006")
}

// ParseMoneyAmount parses strings like "45k", "45K", "45000", "45.000", "45" into integer VND amount.
func ParseMoneyAmount(raw string) (int, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0, fmt.Errorf("vui lòng nhập số tiền, ví dụ: *money 45k")
	}
	s = strings.ToLower(s)
	s = strings.TrimSuffix(s, "vnd")
	s = strings.TrimSuffix(s, "vnđ")
	s = strings.TrimSuffix(s, "đ")
	s = strings.TrimSuffix(s, "d")
	s = strings.TrimSpace(s)

	hasK := false
	if strings.HasSuffix(s, "k") {
		hasK = true
		s = strings.TrimSuffix(s, "k")
	}

	s = strings.ReplaceAll(s, ".", "")
	s = strings.ReplaceAll(s, ",", "")
	s = strings.TrimSpace(s)

	val, err := strconv.Atoi(s)
	if err != nil || val <= 0 {
		return 0, fmt.Errorf("số tiền không hợp lệ: %q", raw)
	}

	if hasK || val < 1000 {
		val *= 1000
	}

	return val, nil
}

// DefaultShuttlePrice is 26,000 VND per shuttlecock as standard for Vinh-CL.
const DefaultShuttlePrice = 26000

var reMult = regexp.MustCompile(`(?i)^\s*(\d+(?:\.\d+)?k?)\s*[*xX]\s*(\d+(?:\.\d+)?k?)\s*(?:quả|qua|cầu|cau)?\s*$`)
var reCauCount = regexp.MustCompile(`(?i)^\s*(\d+)\s*(?:quả|qua|cầu|cau|trái|trai)\s*(?:cầu|cau)?\s*$`)

func cleanPart(s string) string {
	s = strings.TrimSpace(s)
	s = strings.TrimPrefix(s, "sân")
	s = strings.TrimPrefix(s, "san")
	s = strings.TrimSuffix(s, "sân")
	s = strings.TrimSuffix(s, "san")
	return strings.TrimSpace(s)
}

func parseShuttlePart(raw string, isExplicitCau bool) (count int, price int64, fee int64, err error) {
	s := strings.TrimSpace(raw)

	// Check multiplication: e.g. 26*3, 26k*3, 3*26k, 3*26, 26.000 * 3
	if m := reMult.FindStringSubmatch(raw); len(m) == 3 {
		op1Str, op2Str := m[1], m[2]
		var countVal int
		var priceVal int64

		hasK1 := strings.Contains(strings.ToLower(op1Str), "k")
		hasK2 := strings.Contains(strings.ToLower(op2Str), "k")

		if hasK1 && !hasK2 {
			p, err := ParseMoneyAmount(op1Str)
			if err != nil {
				return 0, 0, 0, err
			}
			c, err := strconv.Atoi(op2Str)
			if err != nil {
				return 0, 0, 0, err
			}
			priceVal = int64(p)
			countVal = c
		} else if hasK2 && !hasK1 {
			p, err := ParseMoneyAmount(op2Str)
			if err != nil {
				return 0, 0, 0, err
			}
			c, err := strconv.Atoi(op1Str)
			if err != nil {
				return 0, 0, 0, err
			}
			priceVal = int64(p)
			countVal = c
		} else {
			// e.g. "26*3", "3*26", or "26.000*3"
			p1, err1 := ParseMoneyAmount(op1Str)
			p2, err2 := ParseMoneyAmount(op2Str)
			if err1 == nil && err2 == nil {
				if p1 > p2 {
					priceVal = int64(p1)
					countVal = p2 / 1000
					if countVal == 0 {
						countVal = p2
					}
				} else {
					priceVal = int64(p2)
					countVal = p1 / 1000
					if countVal == 0 {
						countVal = p1
					}
				}
			} else {
				v1, err1 := strconv.Atoi(strings.ReplaceAll(op1Str, ".", ""))
				v2, err2 := strconv.Atoi(strings.ReplaceAll(op2Str, ".", ""))
				if err1 != nil || err2 != nil {
					return 0, 0, 0, fmt.Errorf("không hiểu phép nhân cầu: %q", raw)
				}
				if v1 < v2 {
					countVal = v1
					priceVal = int64(v2)
				} else {
					countVal = v2
					priceVal = int64(v1)
				}
				if priceVal < 1000 {
					priceVal *= 1000
				}
			}
		}

		return countVal, priceVal, int64(countVal) * priceVal, nil
	}

	// Check count only: e.g. "3 cau", "3 quả", "4 trái cầu"
	if m := reCauCount.FindStringSubmatch(raw); len(m) == 2 {
		c, err := strconv.Atoi(m[1])
		if err == nil && c > 0 {
			priceVal := int64(DefaultShuttlePrice)
			return c, priceVal, int64(c) * priceVal, nil
		}
	}

	// If explicit "cau" keyword was present in expression and part is a small number (1-30)
	if isExplicitCau {
		if c, err := strconv.Atoi(s); err == nil && c > 0 && c <= 30 {
			priceVal := int64(DefaultShuttlePrice)
			return c, priceVal, int64(c) * priceVal, nil
		}
	}

	// Check direct money amount: e.g. "45k", "78000"
	amt, err := ParseMoneyAmount(s)
	if err == nil {
		priceVal := int64(DefaultShuttlePrice)
		if int64(amt)%priceVal == 0 {
			countVal := int(int64(amt) / priceVal)
			return countVal, priceVal, int64(amt), nil
		}
		return 0, 0, int64(amt), nil
	}

	return 0, 0, 0, fmt.Errorf("không hiểu số lượng/tiền cầu: %q", raw)
}

// ParseSplitFormula parses badminton split expressions:
// e.g. "360k + 26*3", "360k + 26k*4 cau", "360k san 45k cau", "360k san 3 cau", "450k".
func ParseSplitFormula(expr string) (*SplitBreakdown, error) {
	expr = strings.TrimSpace(expr)
	if expr == "" {
		return nil, fmt.Errorf("vui lòng nhập chi phí, ví dụ: *split 360k + 26*3 hoặc *split 360k san 45k cau")
	}

	var courtStr string
	var shuttleStr string
	isExplicitCau := false

	if strings.Contains(expr, "+") {
		parts := strings.SplitN(expr, "+", 2)
		courtStr = cleanPart(parts[0])
		shuttleStr = strings.TrimSpace(parts[1])
	} else {
		reKeywords := regexp.MustCompile(`(?i)^(.+?)(?:\s*(?:sân|san))\s+(.+?)(?:\s*(?:cầu|cau))?$`)
		if m := reKeywords.FindStringSubmatch(expr); len(m) == 3 {
			courtStr = cleanPart(m[1])
			shuttleStr = strings.TrimSpace(m[2])
			if strings.Contains(strings.ToLower(expr), "cau") || strings.Contains(strings.ToLower(expr), "cầu") {
				isExplicitCau = true
			}
		} else {
			reEndCau := regexp.MustCompile(`(?i)^(.+?)\s+(\d+(?:[*xX]\d+)?\s*(?:cầu|cau|quả|qua)?)$`)
			if m := reEndCau.FindStringSubmatch(expr); len(m) == 3 {
				courtStr = cleanPart(m[1])
				shuttleStr = strings.TrimSpace(m[2])
				isExplicitCau = true
			} else {
				courtStr = cleanPart(expr)
			}
		}
	}

	courtFee, err := ParseMoneyAmount(courtStr)
	if err != nil {
		return nil, fmt.Errorf("tiền sân không hợp lệ (%s): %v", courtStr, err)
	}

	res := &SplitBreakdown{
		CourtFee: int64(courtFee),
	}

	if shuttleStr != "" {
		c, p, f, err := parseShuttlePart(shuttleStr, isExplicitCau)
		if err != nil {
			return nil, err
		}
		res.ShuttleCount = c
		res.ShuttlePrice = p
		res.ShuttleFee = f
	}

	res.TotalFee = res.CourtFee + res.ShuttleFee
	return res, nil
}

// LookupParticipant searches existing attendance state, history, and records for a user by name or ID.
func (m *Manager) LookupParticipant(query string) (userID, username string, ok bool) {
	m.mu.Lock()
	defer m.mu.Unlock()

	clean := strings.ToLower(strings.TrimPrefix(query, "@"))
	clean = strings.TrimSpace(clean)
	if clean == "" {
		return "", "", false
	}

	// 1. Current going participants
	for uid, p := range m.state.GoingParticipants {
		if strings.ToLower(strings.TrimPrefix(p.Username, "@")) == clean || uid == clean {
			return p.UserID, m.ResolveDisplayName(p.UserID, p.Username), true
		}
	}

	// 2. Previous match participants
	for _, p := range m.state.PreviousMatchParticipants {
		if strings.ToLower(strings.TrimPrefix(p.Username, "@")) == clean || p.UserID == clean {
			return p.UserID, m.ResolveDisplayName(p.UserID, p.Username), true
		}
	}

	// 3. Match history
	for _, mh := range m.state.MatchHistory {
		for _, p := range mh.Attendees {
			if strings.ToLower(strings.TrimPrefix(p.Username, "@")) == clean || p.UserID == clean {
				return p.UserID, m.ResolveDisplayName(p.UserID, p.Username), true
			}
		}
	}

	// 4. User registry (known clan profiles & aliases)
	if m.registry != nil {
		if uid, uName, ok := m.registry.LookupUser(clean); ok {
			return uid, m.ResolveDisplayName(uid, uName), true
		}
	}

	return clean, m.ResolveDisplayName("", clean), false
}

// CreateSplitBill parses the split formula, calculates slot price, and creates a BillSession.
// If customParticipants are provided, it splits among them instead of fetching from attendance.
func (m *Manager) CreateSplitBill(expr string, customParticipants ...Participant) (*BillSession, *SplitBreakdown, error) {
	breakdown, err := ParseSplitFormula(expr)
	if err != nil {
		return nil, nil, err
	}

	var matchDay, matchDate string
	var participants []Participant

	if len(customParticipants) > 0 {
		participants = customParticipants
		matchDay, matchDate = m.resolveCustomBillMatch()
	} else {
		matchDay, matchDate, participants = m.GetParticipantsForMoney()
		if len(participants) == 0 {
			return nil, nil, fmt.Errorf("chưa có danh sách người tham gia buổi đánh hôm trước để chia tiền. Bạn có thể tag trực tiếp người tham gia, ví dụ: `*split %s @user1 @user2`", expr)
		}
	}

	totalSlots := 0
	for _, p := range participants {
		totalSlots += p.Slots
	}
	if totalSlots <= 0 {
		totalSlots = len(participants)
	}

	// Round up slot price to the nearest 1,000 VND
	slotPrice := int64(math.Ceil(float64(breakdown.TotalFee)/float64(totalSlots)/1000.0) * 1000)

	m.mu.Lock()
	defer m.mu.Unlock()

	m.archivePreviousBillLocked()

	billID, billNum, billCode := m.nextBillIDLocked()

	items := make(map[string]*BillItem)
	for _, p := range participants {
		userAmount := int64(p.Slots) * slotPrice
		disp := m.ResolveDisplayName(p.UserID, p.Username)
		if disp == "" {
			disp = m.ResolveDisplayName(p.UserID, p.DisplayName)
		}
		if disp == "" {
			disp = p.Username
		}
		items[p.UserID] = &BillItem{
			UserID:      p.UserID,
			Username:    disp,
			DisplayName: disp,
			Slots:       p.Slots,
			Amount:      userAmount,
			Paid:        false,
		}
	}

	bill := &BillSession{
		ID:           billID,
		BillNumber:   billNum,
		BillCode:     billCode,
		MatchDay:     matchDay,
		MatchDate:    matchDate,
		CourtFee:     breakdown.CourtFee,
		ShuttleCount: breakdown.ShuttleCount,
		ShuttlePrice: breakdown.ShuttlePrice,
		ShuttleFee:   breakdown.ShuttleFee,
		TotalAmount:  breakdown.TotalFee,
		TotalSlots:   totalSlots,
		SlotPrice:    slotPrice,
		Items:        items,
		CreatedAt:    time.Now().In(m.cfg.Timezone),
	}

	m.state.CurrentBill = bill
	m.saveStateLocked()
	return bill, breakdown, nil
}

// CreateMoneyBill creates a BillSession with a fixed per-slot price.
// If customParticipants are provided, it splits among them instead of fetching from attendance.
func (m *Manager) CreateMoneyBill(unitAmount int, customParticipants ...Participant) (*BillSession, error) {
	if unitAmount <= 0 {
		return nil, fmt.Errorf("số tiền mỗi slot không hợp lệ")
	}

	var matchDay, matchDate string
	var participants []Participant

	if len(customParticipants) > 0 {
		participants = customParticipants
		matchDay, matchDate = m.resolveCustomBillMatch()
	} else {
		matchDay, matchDate, participants = m.GetParticipantsForMoney()
		if len(participants) == 0 {
			return nil, fmt.Errorf("chưa có danh sách người tham gia buổi đánh hôm trước để chia tiền. Bạn có thể tag trực tiếp người tham gia, ví dụ: `*money %dk @user1 @user2`", unitAmount/1000)
		}
	}

	totalSlots := 0
	for _, p := range participants {
		totalSlots += p.Slots
	}
	if totalSlots <= 0 {
		totalSlots = len(participants)
	}

	slotPrice := int64(unitAmount)
	totalAmount := slotPrice * int64(totalSlots)

	m.mu.Lock()
	defer m.mu.Unlock()

	m.archivePreviousBillLocked()

	billID, billNum, billCode := m.nextBillIDLocked()

	items := make(map[string]*BillItem)
	for _, p := range participants {
		userAmount := int64(p.Slots) * slotPrice
		disp := m.ResolveDisplayName(p.UserID, p.Username)
		if disp == "" {
			disp = m.ResolveDisplayName(p.UserID, p.DisplayName)
		}
		if disp == "" {
			disp = p.Username
		}
		items[p.UserID] = &BillItem{
			UserID:      p.UserID,
			Username:    disp,
			DisplayName: disp,
			Slots:       p.Slots,
			Amount:      userAmount,
			Paid:        false,
		}
	}

	bill := &BillSession{
		ID:          billID,
		BillNumber:  billNum,
		BillCode:    billCode,
		MatchDay:    matchDay,
		MatchDate:   matchDate,
		TotalAmount: totalAmount,
		TotalSlots:  totalSlots,
		SlotPrice:   slotPrice,
		Items:       items,
		CreatedAt:   time.Now().In(m.cfg.Timezone),
	}

	m.state.CurrentBill = bill
	m.saveStateLocked()
	return bill, nil
}

func (m *Manager) nextBillIDLocked() (id string, billNum int, code string) {
	if m.state.NextBillNumber <= 0 {
		maxNum := 0
		if m.state.CurrentBill != nil && m.state.CurrentBill.BillNumber > maxNum {
			maxNum = m.state.CurrentBill.BillNumber
		}
		for _, b := range m.state.BillHistory {
			if b.BillNumber > maxNum {
				maxNum = b.BillNumber
			}
		}
		if maxNum == 0 {
			maxNum = len(m.state.BillHistory)
			if m.state.CurrentBill != nil {
				maxNum++
			}
		}
		m.state.NextBillNumber = maxNum + 1
	}

	billNum = m.state.NextBillNumber
	m.state.NextBillNumber++
	id = strconv.Itoa(billNum)
	code = fmt.Sprintf("CL%d", billNum)
	return id, billNum, code
}

func (m *Manager) archivePreviousBillLocked() {
	if m.state.CurrentBill != nil && len(m.state.CurrentBill.Items) > 0 {
		already := false
		for i, old := range m.state.BillHistory {
			if old.ID == m.state.CurrentBill.ID ||
				(old.BillNumber > 0 && old.BillNumber == m.state.CurrentBill.BillNumber) ||
				(old.MessageID != "" && old.MessageID == m.state.CurrentBill.MessageID) {
				m.state.BillHistory[i] = *m.state.CurrentBill
				already = true
				break
			}
		}
		if !already {
			m.state.BillHistory = append(m.state.BillHistory, *m.state.CurrentBill)
		}
	}
}

func (m *Manager) findBillLocked(filter string) *BillSession {
	filter = strings.TrimSpace(filter)
	if filter == "" {
		return m.state.CurrentBill
	}

	cleanFilter := strings.TrimPrefix(filter, "#")
	cleanFilter = strings.TrimSpace(cleanFilter)
	cleanUpper := strings.ToUpper(cleanFilter)

	// Check if filter is explicitly numeric ID or CL-prefixed ID
	var filterNum int
	isIDFilter := false
	if num, err := strconv.Atoi(cleanFilter); err == nil && num > 0 && len(cleanFilter) < 4 {
		filterNum = num
		isIDFilter = true
	} else if strings.HasPrefix(cleanUpper, "CL") {
		numPart := strings.TrimPrefix(cleanUpper, "CL")
		if num, err := strconv.Atoi(numPart); err == nil && num > 0 {
			filterNum = num
			isIDFilter = true
		}
	}

	matches := func(b *BillSession) bool {
		if b == nil {
			return false
		}
		if isIDFilter {
			return b.BillNumber == filterNum || b.ID == cleanFilter || b.BillCode == cleanUpper
		}
		// Match exact ID (e.g. "1")
		if b.ID == filter || b.ID == cleanFilter {
			return true
		}
		// Match BillCode (e.g. "CL1", "cl1")
		if b.BillCode != "" && (b.BillCode == cleanUpper || strings.EqualFold(b.BillCode, filter)) {
			return true
		}
		// Match date ONLY if filter looks like a date (has '/' or '-' or is 4+ digits) or day name
		if strings.Contains(filter, "/") || strings.Contains(filter, "-") || len(cleanFilter) >= 4 {
			cleanDateFilter := strings.ReplaceAll(filter, "/", "")
			cleanDateFilter = strings.ReplaceAll(cleanDateFilter, "-", "")
			cleanDateFilter = strings.ToLower(cleanDateFilter)
			bDate := strings.ReplaceAll(b.MatchDate, "/", "")
			if cleanDateFilter != "" && strings.Contains(bDate, cleanDateFilter) {
				return true
			}
			if cleanDateFilter != "" && strings.Contains(strings.ToLower(b.MatchDay), cleanDateFilter) {
				return true
			}
		}
		return false
	}

	if matches(m.state.CurrentBill) {
		return m.state.CurrentBill
	}

	for i := len(m.state.BillHistory) - 1; i >= 0; i-- {
		b := &m.state.BillHistory[i]
		if matches(b) {
			return b
		}
	}

	return nil
}

// SetCurrentBillMessageID associates the sent Mezon message ID with the active bill.
func (m *Manager) SetCurrentBillMessageID(msgID string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.state.CurrentBill != nil {
		m.state.CurrentBill.MessageID = msgID
		m.saveStateLocked()
	}
}

// IsCurrentBillMessage returns true if msgID matches any active or historical bill's message ID.
func (m *Manager) IsCurrentBillMessage(msgID string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.state.CurrentBill != nil && m.state.CurrentBill.MessageID == msgID {
		return true
	}
	for _, b := range m.state.BillHistory {
		if b.MessageID == msgID {
			return true
		}
	}
	return false
}

func (m *Manager) findBillByMessageIDLocked(msgID string) *BillSession {
	if msgID != "" {
		if m.state.CurrentBill != nil && m.state.CurrentBill.MessageID == msgID {
			return m.state.CurrentBill
		}
		for i := range m.state.BillHistory {
			if m.state.BillHistory[i].MessageID == msgID {
				return &m.state.BillHistory[i]
			}
		}
	}
	return m.state.CurrentBill
}

func (m *Manager) setPaidByUserIDOrNameOnBill(msgID, userID, username string, paid bool) (*BillItem, *BillSession, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()

	targetBill := m.findBillByMessageIDLocked(msgID)
	if targetBill == nil || len(targetBill.Items) == 0 {
		return nil, nil, false
	}

	applyStatus := func(item *BillItem) (*BillItem, *BillSession, bool) {
		if paid {
			now := time.Now().In(m.cfg.Timezone)
			item.Paid = true
			item.PaidAt = &now
		} else {
			item.Paid = false
			item.PaidAt = nil
		}
		m.saveStateLocked()
		return item, targetBill, true
	}

	if item, ok := targetBill.Items[userID]; ok {
		return applyStatus(item)
	}

	target := strings.ToLower(strings.TrimPrefix(username, "@"))
	for _, item := range targetBill.Items {
		uLower := strings.ToLower(strings.TrimPrefix(item.Username, "@"))
		dLower := strings.ToLower(strings.TrimPrefix(item.DisplayName, "@"))
		if uLower == target || dLower == target || item.UserID == target {
			return applyStatus(item)
		}
	}

	return nil, nil, false
}

// MarkPaidByUserIDOrNameOnBill marks a user as paid on a specific bill (identified by msgID) or current bill.
func (m *Manager) MarkPaidByUserIDOrNameOnBill(msgID, userID, username string) (*BillItem, *BillSession, bool) {
	return m.setPaidByUserIDOrNameOnBill(msgID, userID, username, true)
}

// MarkUnpaidByUserIDOrNameOnBill marks a user as unpaid on a specific bill (identified by msgID) or current bill.
func (m *Manager) MarkUnpaidByUserIDOrNameOnBill(msgID, userID, username string) (*BillItem, *BillSession, bool) {
	return m.setPaidByUserIDOrNameOnBill(msgID, userID, username, false)
}

// MarkPaidByUserIDOrName marks a user as paid by their user ID or username on the active bill.
func (m *Manager) MarkPaidByUserIDOrName(userID, username string) (*BillItem, bool) {
	item, _, ok := m.MarkPaidByUserIDOrNameOnBill("", userID, username)
	return item, ok
}

// MarkPaidSelf marks the sender as paid on the specified bill (or current active bill).
// If the sender is found and was unpaid, it marks them as paid and returns (item, false, ...).
// If the sender is found but was already paid, it returns (item, true, ...).
// If the sender is not on the bill, it returns (nil, false, ...).
func (m *Manager) MarkPaidSelf(userID, username, clanNick, displayName string, filter ...string) (item *BillItem, alreadyPaid bool, totalPaid int64, totalCost int64, paidCount int, totalCount int, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	f := ""
	if len(filter) > 0 {
		f = filter[0]
	}
	targetBill := m.findBillLocked(f)
	if targetBill == nil || len(targetBill.Items) == 0 {
		return nil, false, 0, 0, 0, 0, fmt.Errorf("chưa có hoá đơn nào đang mở. Dùng `*split` hoặc `*money` để tạo hoá đơn")
	}

	// 1. Try matching by UserID if available
	var matched *BillItem
	if userID != "" {
		if it, ok := targetBill.Items[userID]; ok {
			matched = it
		}
	}

	// 2. If not matched yet, try candidate names (username, clanNick, displayName, resolved name)
	if matched == nil {
		candidates := []string{username, clanNick, displayName}
		if userID != "" {
			candidates = append(candidates, m.ResolveDisplayName(userID, username))
		}
		for _, cand := range candidates {
			clean := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(cand), "@"))
			if clean == "" {
				continue
			}
			for _, it := range targetBill.Items {
				uLower := strings.ToLower(strings.TrimPrefix(it.Username, "@"))
				dLower := strings.ToLower(strings.TrimPrefix(it.DisplayName, "@"))
				if uLower == clean || dLower == clean || it.UserID == clean {
					matched = it
					break
				}
			}
			if matched != nil {
				break
			}
		}
	}

	for _, it := range targetBill.Items {
		totalCost += it.Amount
		if it.Paid {
			totalPaid += it.Amount
			paidCount++
		}
	}
	totalCount = len(targetBill.Items)

	if matched == nil {
		return nil, false, totalPaid, totalCost, paidCount, totalCount, nil
	}

	if matched.Paid {
		return matched, true, totalPaid, totalCost, paidCount, totalCount, nil
	}

	now := time.Now().In(m.cfg.Timezone)
	matched.Paid = true
	matched.PaidAt = &now
	totalPaid += matched.Amount
	paidCount++

	m.saveStateLocked()
	return matched, false, totalPaid, totalCost, paidCount, totalCount, nil
}

// MarkPaidBatch marks one or more members as paid on the active bill or a specific date bill.
func (m *Manager) MarkPaidBatch(names []string, filter ...string) (paidItems []*BillItem, notFound []string, totalPaid int64, totalCost int64, paidCount int, totalCount int, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	f := ""
	if len(filter) > 0 {
		f = filter[0]
	}
	targetBill := m.findBillLocked(f)
	if targetBill == nil || len(targetBill.Items) == 0 {
		return nil, nil, 0, 0, 0, 0, fmt.Errorf("chưa có hoá đơn nào đang mở. Dùng `*split` hoặc `*money` để tạo hoá đơn")
	}

	now := time.Now().In(m.cfg.Timezone)
	for _, raw := range names {
		clean := strings.ToLower(strings.TrimPrefix(raw, "@"))
		clean = strings.TrimSpace(clean)
		if clean == "" {
			continue
		}

		var matched *BillItem
		for _, item := range targetBill.Items {
			uLower := strings.ToLower(strings.TrimPrefix(item.Username, "@"))
			dLower := strings.ToLower(strings.TrimPrefix(item.DisplayName, "@"))
			if uLower == clean || dLower == clean || item.UserID == clean {
				matched = item
				break
			}
		}

		if matched != nil {
			matched.Paid = true
			matched.PaidAt = &now
			paidItems = append(paidItems, matched)
		} else {
			notFound = append(notFound, raw)
		}
	}

	for _, item := range targetBill.Items {
		totalCost += item.Amount
		totalCount++
		if item.Paid {
			totalPaid += item.Amount
			paidCount++
		}
	}

	m.saveStateLocked()
	return paidItems, notFound, totalPaid, totalCost, paidCount, totalCount, nil
}

// MarkUnpaidOnBill marks one or more members as unpaid on a specific bill (identified by msgID) or active bill.
func (m *Manager) MarkUnpaidOnBill(msgID string, names []string) (unmarked []*BillItem, notFound []string, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	targetBill := m.findBillByMessageIDLocked(msgID)
	if targetBill == nil || len(targetBill.Items) == 0 {
		return nil, nil, fmt.Errorf("chưa có hoá đơn nào đang mở")
	}

	for _, raw := range names {
		clean := strings.ToLower(strings.TrimPrefix(raw, "@"))
		clean = strings.TrimSpace(clean)
		if clean == "" {
			continue
		}

		var matched *BillItem
		for _, item := range targetBill.Items {
			uLower := strings.ToLower(strings.TrimPrefix(item.Username, "@"))
			dLower := strings.ToLower(strings.TrimPrefix(item.DisplayName, "@"))
			if uLower == clean || dLower == clean || item.UserID == clean {
				matched = item
				break
			}
		}

		if matched != nil {
			matched.Paid = false
			matched.PaidAt = nil
			unmarked = append(unmarked, matched)
		} else {
			notFound = append(notFound, raw)
		}
	}

	m.saveStateLocked()
	return unmarked, notFound, nil
}

// MarkUnpaidBatch marks one or more members as unpaid on the active bill or filtered date bill.
func (m *Manager) MarkUnpaidBatch(names []string, filter ...string) (unmarked []*BillItem, notFound []string, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	f := ""
	if len(filter) > 0 {
		f = filter[0]
	}
	targetBill := m.findBillLocked(f)
	if targetBill == nil || len(targetBill.Items) == 0 {
		if f != "" {
			return nil, nil, fmt.Errorf("không tìm thấy hoá đơn cho ngày: %s", f)
		}
		return nil, nil, fmt.Errorf("chưa có hoá đơn nào đang mở. Dùng `*split` hoặc `*money` để tạo hoá đơn")
	}

	for _, raw := range names {
		clean := strings.ToLower(strings.TrimPrefix(raw, "@"))
		clean = strings.TrimSpace(clean)
		if clean == "" {
			continue
		}

		var matched *BillItem
		for _, item := range targetBill.Items {
			uLower := strings.ToLower(strings.TrimPrefix(item.Username, "@"))
			dLower := strings.ToLower(strings.TrimPrefix(item.DisplayName, "@"))
			if uLower == clean || dLower == clean || item.UserID == clean {
				matched = item
				break
			}
		}

		if matched != nil {
			matched.Paid = false
			matched.PaidAt = nil
			unmarked = append(unmarked, matched)
		} else {
			notFound = append(notFound, raw)
		}
	}

	m.saveStateLocked()
	return unmarked, notFound, nil
}

// GetBillStatus returns the bill breakdown, paid list, and unpaid list (optionally filtered by date).
func (m *Manager) GetBillStatus(filter ...string) (bill *BillSession, paid []*BillItem, unpaid []*BillItem, totalPaid int64, totalCost int64, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	f := ""
	if len(filter) > 0 {
		f = filter[0]
	}
	bill = m.findBillLocked(f)
	if bill == nil || len(bill.Items) == 0 {
		if f != "" {
			return nil, nil, nil, 0, 0, fmt.Errorf("không tìm thấy hoá đơn cho ngày: %s", f)
		}
		return nil, nil, nil, 0, 0, fmt.Errorf("chưa có hoá đơn nào đang mở. Dùng `*split` hoặc `*money` để tạo hoá đơn")
	}

	for _, item := range bill.Items {
		totalCost += item.Amount
		if item.Paid {
			totalPaid += item.Amount
			paid = append(paid, item)
		} else {
			unpaid = append(unpaid, item)
		}
	}

	sort.Slice(paid, func(i, j int) bool {
		return paid[i].Username < paid[j].Username
	})
	sort.Slice(unpaid, func(i, j int) bool {
		return unpaid[i].Username < unpaid[j].Username
	})

	return bill, paid, unpaid, totalPaid, totalCost, nil
}

// GetUnpaidList returns participants who have not paid yet (optionally filtered by date).
func (m *Manager) GetUnpaidList(filter ...string) (bill *BillSession, unpaid []*BillItem, totalUnpaid int64, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	f := ""
	if len(filter) > 0 {
		f = filter[0]
	}
	bill = m.findBillLocked(f)
	if bill == nil || len(bill.Items) == 0 {
		if f != "" {
			return nil, nil, 0, fmt.Errorf("không tìm thấy hoá đơn cho ngày: %s", f)
		}
		return nil, nil, 0, fmt.Errorf("chưa có hoá đơn nào đang mở. Dùng `*split` hoặc `*money` để tạo hoá đơn")
	}

	for _, item := range bill.Items {
		if !item.Paid {
			totalUnpaid += item.Amount
			unpaid = append(unpaid, item)
		}
	}

	sort.Slice(unpaid, func(i, j int) bool {
		return unpaid[i].Username < unpaid[j].Username
	})

	return bill, unpaid, totalUnpaid, nil
}

// ArchiveCurrentMatch archives active and past session attendance into MatchHistory.
func (m *Manager) ArchiveCurrentMatch(now time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.ensureSessionsLocked()
	before := len(m.state.MatchHistory)
	for _, s := range m.sortedSessionsLocked() {
		m.syncMatchHistoryForSessionLocked(s, now)
	}
	if len(m.state.MatchHistory) != before || len(m.state.Sessions) > 0 {
		m.saveStateLocked()
	}
}

func parseTargetMonthYear(raw string, now time.Time) (month int, year int, label string, err error) {
	raw = strings.TrimSpace(raw)
	low := strings.ToLower(raw)
	low = strings.TrimPrefix(low, "tháng ")
	low = strings.TrimPrefix(low, "thang ")
	raw = strings.TrimSpace(low)
	if raw == "" {
		return int(now.Month()), now.Year(), fmt.Sprintf("%02d/%04d", now.Month(), now.Year()), nil
	}
	norm := strings.ReplaceAll(raw, ".", "/")
	if strings.Contains(norm, "/") {
		parts := strings.Split(norm, "/")
		if len(parts) == 2 {
			m, err1 := strconv.Atoi(strings.TrimSpace(parts[0]))
			y, err2 := strconv.Atoi(strings.TrimSpace(parts[1]))
			if y < 100 {
				y += 2000
			}
			if err1 == nil && err2 == nil && m >= 1 && m <= 12 && y >= 2000 && y <= 2100 {
				return m, y, fmt.Sprintf("%02d/%04d", m, y), nil
			}
		}
	} else if strings.Contains(raw, "-") {
		parts := strings.Split(raw, "-")
		if len(parts) == 2 {
			p0, p1 := strings.TrimSpace(parts[0]), strings.TrimSpace(parts[1])
			var m, y int
			var err1, err2 error
			if len(p0) == 4 {
				y, err1 = strconv.Atoi(p0)
				m, err2 = strconv.Atoi(p1)
			} else {
				m, err1 = strconv.Atoi(p0)
				y, err2 = strconv.Atoi(p1)
				if err2 == nil && y < 100 {
					y += 2000
				}
			}
			if err1 == nil && err2 == nil && m >= 1 && m <= 12 && y >= 2000 && y <= 2100 {
				return m, y, fmt.Sprintf("%02d/%04d", m, y), nil
			}
		}
	} else {
		m, err := strconv.Atoi(raw)
		if err == nil && m >= 1 && m <= 12 {
			return m, now.Year(), fmt.Sprintf("%02d/%04d", m, now.Year()), nil
		}
	}
	return 0, 0, "", fmt.Errorf("định dạng tháng không hợp lệ (ví dụ: `*bxh` hoặc `*bxh 11/2026`)")
}

// GetLeaderboardText generates the formatted leaderboard for the specified month/year.
func (m *Manager) GetLeaderboardText(monthInput string, now time.Time) (string, error) {
	if m.cfg.Timezone != nil {
		now = now.In(m.cfg.Timezone)
	}
	month, year, label, err := parseTargetMonthYear(monthInput, now)
	if err != nil {
		return "", err
	}

	todayEnd := time.Date(now.Year(), now.Month(), now.Day(), 23, 59, 59, 0, now.Location())

	m.mu.Lock()
	m.ensureSessionsLocked()

	recordByDate := make(map[string]MatchRecord)
	for _, r := range m.state.MatchHistory {
		if r.MatchDate == "" {
			continue
		}
		recordByDate[r.MatchDate] = r
	}

	// Merge live sessions (on or before today) as authoritative source over archived records
	for _, s := range m.state.Sessions {
		if s == nil || s.MatchDate == "" {
			continue
		}
		if s.Canceled {
			delete(recordByDate, s.MatchDate)
			continue
		}
		if t, ok := m.parseSessionDate(s.MatchDate); ok && t.After(todayEnd) {
			continue
		}
		attendees := m.sessionParticipantsLocked(s)
		absentees := m.sessionAbsenteesLocked(s)
		if len(attendees) == 0 && len(absentees) == 0 {
			continue
		}
		sid := s.SessionID
		if sid == "" {
			sid = "match-" + s.MatchDate
		}
		recordByDate[s.MatchDate] = MatchRecord{
			SessionID:   sid,
			MatchDay:    s.MatchDay,
			MatchDate:   s.MatchDate,
			Attendees:   attendees,
			Absentees:   absentees,
			CompletedAt: now,
		}
	}
	m.mu.Unlock()

	var monthMatches []MatchRecord
	for _, r := range recordByDate {
		parts := strings.Split(r.MatchDate, "/")
		if len(parts) == 3 {
			mVal, _ := strconv.Atoi(parts[1])
			yVal, _ := strconv.Atoi(parts[2])
			if mVal == month && yVal == year {
				monthMatches = append(monthMatches, r)
			}
		}
	}

	if len(monthMatches) == 0 {
		return fmt.Sprintf("⚠️ Chưa có dữ liệu buổi đánh cầu nào trong tháng **%s**!", label), nil
	}

	type statsHolder struct {
		username    string
		matches     int
		slots       int
		absentCount int
	}

	statsMap := make(map[string]*statsHolder)
	getStats := func(uid, uname string) (*statsHolder, string) {
		disp := m.ResolveDisplayName(uid, uname)
		if disp == "" {
			disp = uname
		}
		key := strings.ToLower(disp)
		if s, ok := statsMap[key]; ok {
			return s, key
		}
		s := &statsHolder{username: disp}
		statsMap[key] = s
		return s, key
	}

	totalMatches := len(monthMatches)
	for _, match := range monthMatches {
		attendedKeys := make(map[string]bool)
		absentKeys := make(map[string]bool)
		for _, att := range match.Attendees {
			s, key := getStats(att.UserID, att.Username)
			slots := att.Slots
			if slots <= 0 {
				slots = 1
			}
			if !attendedKeys[key] {
				s.matches++
				attendedKeys[key] = true
			}
			s.slots += slots
		}
		for _, abs := range match.Absentees {
			s, key := getStats("", abs)
			if attendedKeys[key] || absentKeys[key] {
				continue
			}
			absentKeys[key] = true
			s.absentCount++
		}
	}

	var goingList []*statsHolder
	var absentList []*statsHolder
	for _, s := range statsMap {
		if s.matches > 0 {
			goingList = append(goingList, s)
		}
		if s.absentCount > 0 {
			absentList = append(absentList, s)
		}
	}

	sort.Slice(goingList, func(i, j int) bool {
		if goingList[i].matches != goingList[j].matches {
			return goingList[i].matches > goingList[j].matches
		}
		if goingList[i].slots != goingList[j].slots {
			return goingList[i].slots > goingList[j].slots
		}
		return goingList[i].username < goingList[j].username
	})

	sort.Slice(absentList, func(i, j int) bool {
		if absentList[i].absentCount != absentList[j].absentCount {
			return absentList[i].absentCount > absentList[j].absentCount
		}
		return absentList[i].username < absentList[j].username
	})

	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("🏆 **[BẢNG XẾP HẠNG CẦU LÔNG - THÁNG %s]** 🏸\n\n", label))
	sb.WriteString(fmt.Sprintf("📅 Tổng số buổi đã tổ chức: **%d buổi**\n\n", totalMatches))

	// Section 1: Top Chăm chỉ (with competition ranking for ties)
	sb.WriteString("🌟 **BẢNG VÀNG CHĂM CHỈ (CHIẾN THẦN QUẬT CẦU):**\n")
	if len(goingList) == 0 {
		sb.WriteString("• Chưa có ai tham gia buổi nào trong tháng.\n")
	} else {
		rank := 0
		for idx, s := range goingList {
			if idx == 0 || s.matches != goingList[idx-1].matches || s.slots != goingList[idx-1].slots {
				rank = idx + 1
			}
			if idx >= 10 && rank > 3 {
				break
			}
			rate := (float64(s.matches) / float64(totalMatches)) * 100.0
			slotInfo := fmt.Sprintf("%d slot", s.slots)
			rateInfo := fmt.Sprintf("%.0f%%", rate)

			switch rank {
			case 1:
				sb.WriteString(fmt.Sprintf("1. 👑 **@%s**: %d/%d buổi (%s • %s) - *👑 Chiến thần quật cầu*\n",
					s.username, s.matches, totalMatches, rateInfo, slotInfo))
			case 2:
				sb.WriteString(fmt.Sprintf("2. 🥈 **@%s**: %d/%d buổi (%s • %s)\n",
					s.username, s.matches, totalMatches, rateInfo, slotInfo))
			case 3:
				sb.WriteString(fmt.Sprintf("3. 🥉 **@%s**: %d/%d buổi (%s • %s)\n",
					s.username, s.matches, totalMatches, rateInfo, slotInfo))
			default:
				sb.WriteString(fmt.Sprintf("• **@%s**: %d/%d buổi (%s • %s)\n",
					s.username, s.matches, totalMatches, rateInfo, slotInfo))
			}
		}
	}

	sb.WriteString("\n")

	// Section 2: Top Chúa sủi (with competition ranking for ties)
	sb.WriteString("🍗 **BẢNG PHONG THẦN \"CHÚA SỦI\" CỦA THÁNG:**\n")
	if len(absentList) == 0 {
		sb.WriteString("🎉 *Tháng này không ai xin off buổi nào! Tinh thần thể thao của anh em quá tuyệt vời!* 🔥\n")
	} else {
		rank := 0
		for idx, s := range absentList {
			if idx == 0 || s.absentCount != absentList[idx-1].absentCount {
				rank = idx + 1
			}
			if idx >= 5 && rank > 2 {
				break
			}
			switch rank {
			case 1:
				sb.WriteString(fmt.Sprintf("1. 🍗 **@%s**: **%d lần** báo bận/off - *🍗 Chúa sủi của tháng*\n",
					s.username, s.absentCount))
			case 2:
				sb.WriteString(fmt.Sprintf("2. 🦥 **@%s**: **%d lần** báo bận/off\n",
					s.username, s.absentCount))
			default:
				sb.WriteString(fmt.Sprintf("• **@%s**: %d lần báo bận/off\n",
					s.username, s.absentCount))
			}
		}
	}

	sb.WriteString("\n💪 *Chúc toàn thể anh em Vinh-CL luôn giữ vững phong độ và đam mê quật cầu thật cháy nhé!* 🔥🏸")
	return sb.String(), nil
}
