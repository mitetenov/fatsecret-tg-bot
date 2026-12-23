package fsbot

import (
	"context"
	"errors"
	"fmt"
	"html"
	"log/slog"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
)

type dialogue struct {
	Kind, Token, Secret, Barcode, ServingID string
	DraftID                                 int64
	Index                                   int
	Pending                                 *Message // food sent before the account was linked
}
type App struct {
	Config Config
	Store  *Store
	FS     *FatSecret
	LLM    *LLM
	OFF    *FoodFacts
	TG     *Telegram
	mu     sync.Mutex
	states map[int64]dialogue
}

func NewApp(c Config, s *Store) *App {
	return &App{Config: c, Store: s, FS: NewFatSecret(c.ConsumerKey, c.ConsumerSecret), LLM: NewLLM(c), OFF: NewFoodFacts(), TG: NewTelegram(c.TelegramToken), states: map[int64]dialogue{}}
}
func (a *App) state(id int64) dialogue { a.mu.Lock(); defer a.mu.Unlock(); return a.states[id] }
func (a *App) setState(id int64, d dialogue) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if d.Kind == "" {
		delete(a.states, id)
	} else {
		a.states[id] = d
	}
}
func (a *App) Handle(ctx context.Context, u Update) error {
	if u.Callback != nil {
		c := u.Callback
		if c.Message == nil || c.Message.Chat.Type != "private" {
			return nil
		}
		return a.callback(ctx, c)
	}
	m := u.Message
	if m == nil || m.Chat.Type != "private" {
		return nil
	}
	return a.message(ctx, m)
}
func (a *App) gate(ctx context.Context, id, chat int64) (*User, error) {
	u, e := a.Store.EnsureUser(id)
	if e != nil {
		return nil, e
	}
	if id != a.Config.OwnerID && !u.Allowed {
		_, e = a.TG.Send(ctx, chat, fmt.Sprintf("Бот личный, доступ по приглашению.\nТвой id: <code>%d</code>", id), nil)
		return nil, e
	}
	return u, nil
}
func (a *App) linked(ctx context.Context, u *User, chat int64) (bool, error) {
	if u.Linked() {
		return true, nil
	}
	return false, a.askLink(ctx, chat, "Сначала привяжи аккаунт FatSecret, это минута.")
}
func (a *App) askLink(ctx context.Context, chat int64, text string) error {
	_, e := a.TG.Send(ctx, chat, text, linkKeyboard)
	return e
}

// keepForLater remembers food sent before linking and replays it once linking is done.
func (a *App) keepForLater(ctx context.Context, st dialogue, m *Message) error {
	st.Pending = m
	if st.Kind == "pin" {
		a.setState(m.From.ID, st)
		_, e := a.TG.Send(ctx, m.Chat.ID, "Запомнил, разберу сразу после привязки. Осталось прислать PIN от FatSecret.", nil)
		return e
	}
	a.setState(m.From.ID, dialogue{Kind: "unlinked", Pending: m})
	return a.askLink(ctx, m.Chat.ID, "Запомнил! Привяжи аккаунт FatSecret — и сразу покажу карточку.")
}
func (a *App) link(ctx context.Context, id, chat int64) error {
	token, secret, url, e := a.FS.RequestToken(ctx)
	if e != nil {
		slog.Warn("FatSecret не выдал токен", "error", e)
		return a.askLink(ctx, chat, "FatSecret сейчас не отвечает. Попробуй ещё раз через минуту.")
	}
	a.setState(id, dialogue{Kind: "pin", Token: token, Secret: secret, Pending: a.state(id).Pending})
	_, e = a.TG.Send(ctx, chat, "1. Открой FatSecret и разреши доступ.\n2. Скопируй PIN, который он покажет, и пришли его сюда.", Keyboard{[][]Button{{{Text: "Открыть FatSecret", URL: url}}}})
	return e
}
func (a *App) today(u *User) string {
	day, _, e := Resolve(a.tz(u), time.Now(), "", "")
	if e != nil {
		return ""
	}
	return day
}
func (a *App) recentFoods(ctx context.Context, u *User) []Candidate {
	recent, e := a.FS.Recent(ctx, u)
	if e != nil {
		slog.Info("недавние продукты недоступны")
	}
	return recent
}
func (a *App) tz(u *User) string { return first(u.TZ, a.Config.DefaultTZ) }

var barcodePattern = regexp.MustCompile(`^[0-9]{8,14}$`)
var bareAmountPattern = regexp.MustCompile(`(?i)^[0-9]{1,4}([.,][0-9]+)?\s*` + unitPattern + `?$`)

// A pending question must not swallow the next meal: a photo or a phrase that cannot
// be the answer drops the question instead of repeating it forever.
func startsNewFood(st dialogue, m *Message, text string, linked bool) bool {
	hasImage := m.ImageID() != ""
	switch st.Kind {
	case "amount", "portions":
		_, _, isAmount := ParseAmount(text)
		code, _ := SplitBarcode(text)
		return hasImage || !isAmount && strings.ContainsFunc(text, unicode.IsLetter) || code != ""
	case "tz":
		code, _ := SplitBarcode(text)
		return hasImage || code != "" || strings.Contains(text, " ") && !strings.EqualFold(text, "по умолчанию")
	case "pin":
		return linked && (hasImage || strings.Contains(text, " "))
	}
	return false
}

func (a *App) message(ctx context.Context, m *Message) error {
	id, chat := m.From.ID, m.Chat.ID
	text := strings.TrimSpace(m.Text)
	cmd, arg, _ := strings.Cut(text, " ")
	cmd = strings.Split(cmd, "@")[0]
	if cmd == "/attribution" {
		_, e := a.TG.Send(ctx, chat, Attribution, nil)
		return e
	}
	u, e := a.gate(ctx, id, chat)
	if e != nil || u == nil {
		return e
	}
	send := func(s string) error { _, e := a.TG.Send(ctx, chat, s, nil); return e }
	switch cmd {
	case "/start", "/help":
		if !u.Linked() {
			return a.askLink(ctx, chat, StartText)
		}
		_, e := a.TG.Send(ctx, chat, HelpText, recentKeyboard)
		return e
	case "/allow":
		if id != a.Config.OwnerID {
			return nil
		}
		invited, e := strconv.ParseInt(strings.TrimSpace(arg), 10, 64)
		if e != nil || invited <= 0 {
			return send("Использование: <code>/allow 123456789</code>")
		}
		if e = a.Store.Allow(invited); e != nil {
			return e
		}
		return send(fmt.Sprintf("Доступ открыт для <code>%d</code>.", invited))
	case "/link":
		return a.link(ctx, id, chat)
	case "/tz":
		return a.setTZ(ctx, id, chat, strings.TrimSpace(arg))
	case "/recent":
		ok, e := a.linked(ctx, u, chat)
		if e != nil || !ok {
			return e
		}
		return a.recent(ctx, chat, u)
	case "/undo":
		ok, e := a.linked(ctx, u, chat)
		if e != nil || !ok {
			return e
		}
		return a.undo(ctx, chat, u, 0, 0)
	}
	st := a.state(id)
	if startsNewFood(st, m, text, u.Linked()) {
		a.setState(id, dialogue{})
		st = dialogue{}
	}
	switch st.Kind {
	case "pin":
		if m.ImageID() != "" || strings.Contains(text, " ") || len(text) >= 12 {
			return a.keepForLater(ctx, st, m)
		}
		if text == "" {
			return send("Жду PIN, который показал FatSecret.")
		}
		token, secret, e := a.FS.AccessToken(ctx, st.Token, st.Secret, text)
		if e != nil {
			_, e = a.TG.Send(ctx, chat, "PIN не подошёл. Проверь его и пришли ещё раз или начни заново.", Keyboard{[][]Button{{{Text: "🔗 Начать заново", Data: "link"}}}})
			return e
		}
		if e = a.Store.SaveLink(id, token, secret); e != nil {
			return e
		}
		a.setState(id, dialogue{})
		_, e = a.TG.Send(ctx, chat, "✅ Аккаунт привязан. Пиши или фотографируй, что съел.\n\nЧасовой пояс: "+html.EscapeString(a.tz(u))+". По нему я определяю день и приём пищи.", Keyboard{[][]Button{{{Text: "🕐 Другой часовой пояс", Data: "tz:"}}}})
		if e != nil || st.Pending == nil {
			return e
		}
		return a.message(ctx, st.Pending)
	case "tz":
		return a.setTZ(ctx, id, chat, text)
	case "amount", "portions":
		n, unit, ok := ParseAmount(text)
		if !ok {
			return send("Нужно положительное число, например <code>150</code>.")
		}
		if st.Kind == "portions" && (unit == "g" || unit == "ml") {
			return send("Вес этой порции неизвестен — пришли, сколько порций съел, например <code>1,5</code>.")
		}
		a.setState(id, dialogue{})
		return a.editAmount(ctx, chat, u, st, n, unit)
	}
	if !u.Linked() && (m.ImageID() != "" || text != "" && !strings.HasPrefix(text, "/")) {
		return a.keepForLater(ctx, st, m)
	}
	ok, e := a.linked(ctx, u, chat)
	if e != nil || !ok {
		return e
	}
	if m.ImageID() != "" {
		a.setState(id, dialogue{})
		return a.photo(ctx, m, u, st.Barcode)
	}
	if text == "" {
		if m.Document != nil {
			return send("Такой файл не прочитаю. Пришли картинку как фото или файлом JPEG, PNG или WebP.")
		}
		return send("Понимаю текст, фото еды или упаковки и штрих-код. Подробнее: /help")
	}
	a.setState(id, dialogue{})
	if code, note := SplitBarcode(text); code != "" {
		return a.barcode(ctx, m, u, code, ParseNote(note))
	}
	if bareAmountPattern.MatchString(text) {
		draftID, d, e := a.Store.LastDraft(id, 0)
		if e != nil {
			return e
		}
		if d != nil && len(d.Items) == 1 {
			n, unit, ok := ParseAmount(text)
			if !ok {
				return send("Количество должно быть положительным.")
			}
			return a.editAmount(ctx, chat, u, dialogue{DraftID: draftID, Index: 0, Kind: "amount"}, n, unit)
		}
	}
	note, e := a.TG.Send(ctx, chat, "Разбираю…", nil)
	if e != nil {
		return e
	}
	draftID, open, e := a.openDraft(id)
	if e != nil {
		return e
	}
	var r Recognition
	if open != nil {
		r, e = a.LLM.Reply(ctx, text, open)
	} else {
		r, e = a.LLM.Text(ctx, text)
	}
	if e != nil {
		return a.TG.Edit(ctx, chat, note, LLMFailure(e, false), nil)
	}
	if r.Revision != nil {
		return a.revise(ctx, chat, note, u, draftID, r.Revision)
	}
	return a.present(ctx, chat, note, u, r, "")
}
func (a *App) setTZ(ctx context.Context, id, chat int64, tz string) error {
	if tz == "" {
		a.setState(id, dialogue{Kind: "tz"})
		_, e := a.TG.Send(ctx, chat, "Выбери город со своим временем или пришли название пояса, например <code>"+html.EscapeString(a.Config.DefaultTZ)+"</code>.", timezoneKeyboard())
		return e
	}
	if strings.EqualFold(tz, "default") || strings.EqualFold(tz, "по умолчанию") {
		tz = a.Config.DefaultTZ
	}
	for _, city := range timezones {
		if strings.EqualFold(tz, city[0]) {
			tz = city[1]
		}
	}
	if _, e := LoadTimezone(tz); e != nil {
		_, e = a.TG.Send(ctx, chat, "Не знаю такого пояса. Нужно имя из базы IANA, например <code>Asia/Tbilisi</code> или <code>Europe/Berlin</code>. Или выбери город.", timezoneKeyboard())
		return e
	}
	if e := a.Store.SetTZ(id, tz); e != nil {
		return e
	}
	a.setState(id, dialogue{})
	_, e := a.TG.Send(ctx, chat, "Часовой пояс: <b>"+html.EscapeString(tz)+"</b>. Можно писать еду.", nil)
	return e
}

// undo deletes the entries of one draft, or the newest ones when draft is 0.
// The button edits its own report (card); the command sends a new message.
func (a *App) undo(ctx context.Context, chat int64, u *User, draft, card int64) error {
	reply := func(s string, k any) error {
		if card != 0 {
			return a.TG.Edit(ctx, chat, card, s, k)
		}
		_, e := a.TG.Send(ctx, chat, s, k)
		return e
	}
	id, ids, e := a.Store.ClaimBatch(u.ID, draft)
	if e != nil {
		return e
	}
	if id == 0 {
		return reply("Нечего отменять: запись уже отменена или сейчас обрабатывается.", nil)
	}
	defer func() {
		if e := a.Store.ReleaseBatch(id, u.ID); e != nil {
			slog.Error("не удалось освободить отмену", "error", e)
		}
	}()
	removed := 0
	failed := []string{}
	for _, entry := range ids {
		e := a.FS.DeleteEntry(ctx, u, entry)
		if e != nil {
			failed = append(failed, e.Error())
			continue
		}
		if e = a.Store.RecordUndo(id, u.ID, entry); e != nil {
			return e
		}
		removed++
	}
	answer := fmt.Sprintf("↩️ Отменил. Удалено из дневника: %d.", removed)
	if len(failed) == 0 {
		return reply(answer, nil)
	}
	answer += "\nНе удалось удалить: " + html.EscapeString(strings.Join(failed[:min(3, len(failed))], "; "))
	if draft != 0 {
		return reply(answer, UndoKeyboard(draft))
	}
	return reply(answer+"\nПовторить: /undo", nil)
}
func (a *App) show(ctx context.Context, chat, note int64, u *User, d *Draft) error {
	d.CardMessageID = note
	id, e := a.Store.SaveDraft(u.ID, d)
	if e != nil {
		return e
	}
	return a.TG.Edit(ctx, chat, note, RenderDraft(d, a.today(u)), DraftKeyboard(id, d))
}
func (a *App) present(ctx context.Context, chat, note int64, u *User, r Recognition, code string) error {
	d, e := BuildDraft(ctx, a.FS, r, a.tz(u), a.recentFoods(ctx, u), code)
	if e != nil {
		return e
	}
	slog.Info("распознан черновик", "items", len(d.Items), "kind", r.Kind)
	return a.show(ctx, chat, note, u, d)
}
func (a *App) lookupFood(ctx context.Context, u *User, code string) (string, error) {
	id, e := a.Store.BoundFood(u.ID, code)
	if e != nil || id != "" {
		return id, e
	}
	id, e = a.FS.Barcode(ctx, code)
	var fe *FSError
	if errors.As(e, &fe) {
		// The plan may not include barcodes; other sources can still know the product.
		slog.Warn("FatSecret отклонил поиск по штрих-коду", "code", fe.Code, "error", e)
		return "", nil
	}
	return id, e
}

// product asks the free database first and spends at most one LLM request:
// a translation of a found name or, if nothing is found, a web search.
func (a *App) product(ctx context.Context, code string) *Product {
	code = CanonicalGTIN(code, "")
	if code == "" {
		return nil
	}
	if p := a.OFF.Lookup(ctx, code); p != nil {
		if !Readable(p.Name) && !a.LLM.Translate(ctx, p) {
			return nil
		}
		return p
	}
	// The search prompt already asks for a readable name.
	if p := a.LLM.Lookup(ctx, code); p != nil && Readable(p.Name) {
		return p
	}
	return nil
}
func (a *App) showFood(ctx context.Context, chat, note int64, u *User, id string, n Note) error {
	d, e := DraftFromFood(ctx, a.FS, id, a.tz(u), n)
	if e != nil {
		return e
	}
	return a.show(ctx, chat, note, u, d)
}
func (a *App) barcode(ctx context.Context, m *Message, u *User, code string, n Note) error {
	code = CanonicalGTIN(code, "")
	if code == "" {
		_, e := a.TG.Send(ctx, m.Chat.ID, "Штрих-код неверной длины или с неправильной контрольной цифрой.", nil)
		return e
	}
	note, e := a.TG.Send(ctx, m.Chat.ID, "Ищу по штрих-коду…", nil)
	if e != nil {
		return e
	}
	id, e := a.lookupFood(ctx, u, code)
	if e != nil {
		return e
	}
	if id != "" {
		return a.showFood(ctx, m.Chat.ID, note, u, id, n)
	}
	if p := a.product(ctx, code); p != nil {
		d, e := DraftFromProduct(ctx, a.FS, *p, a.tz(u), code, n)
		if e != nil {
			return e
		}
		return a.show(ctx, m.Chat.ID, note, u, d)
	}
	return a.askLabel(ctx, m.Chat.ID, note, u, code)
}
func (a *App) askLabel(ctx context.Context, chat, note int64, u *User, code string) error {
	a.setState(u.ID, dialogue{Kind: "label", Barcode: code})
	return a.TG.Edit(ctx, chat, note, BarcodeUnknown, nil)
}

// photo gets the code of a product that was already searched for when the user
// answers with its label: the picture is read then, and nothing is searched again.
func (a *App) photo(ctx context.Context, m *Message, u *User, code string) error {
	note, e := a.TG.Send(ctx, m.Chat.ID, "Смотрю фото…", nil)
	if e != nil {
		return e
	}
	image, e := a.TG.Download(ctx, m.ImageID())
	if e != nil {
		return e
	}
	if scanned := DecodeBarcode(image); scanned != "" && scanned != code {
		id, e := a.lookupFood(ctx, u, scanned)
		if e != nil {
			return e
		}
		if id != "" {
			return a.showFood(ctx, m.Chat.ID, note, u, id, ParseNote(m.Caption))
		}
		if p := a.product(ctx, scanned); p != nil {
			d, e := DraftFromProduct(ctx, a.FS, *p, a.tz(u), scanned, ParseNote(m.Caption))
			if e != nil {
				return e
			}
			return a.show(ctx, m.Chat.ID, note, u, d)
		}
		return a.askLabel(ctx, m.Chat.ID, note, u, scanned)
	}
	r, e := a.LLM.Photo(ctx, image, m.Caption, code)
	if e != nil {
		if code != "" {
			a.setState(u.ID, dialogue{Kind: "label", Barcode: code}) // the next photo is still about it
		}
		return a.TG.Edit(ctx, m.Chat.ID, note, LLMFailure(e, true), nil)
	}
	applyCaption(&r, m.Caption)
	return a.present(ctx, m.Chat.ID, note, u, r, code)
}

// applyCaption trusts the amount the user typed over the printed or estimated one.
func applyCaption(r *Recognition, caption string) {
	n := ParseNote(caption)
	for p := range r.Items {
		i := &r.Items[p]
		i.Meal, i.DateHint = first(n.Meal, i.Meal), first(n.DateHint, i.DateHint)
		if len(r.Items) == 1 && !n.Missing {
			i.Amount, i.Unit = n.Amount, first(n.Unit, i.Unit)
		}
	}
}
func (a *App) saveCard(ctx context.Context, chat, id int64, u *User, d *Draft) error {
	d.ReviewPrompted = false
	d.Refresh()
	if e := a.Store.UpdateDraft(id, u.ID, d); e != nil {
		return e
	}
	text := RenderDraft(d, a.today(u))
	if d.CardMessageID != 0 {
		if e := a.TG.Edit(ctx, chat, d.CardMessageID, text, DraftKeyboard(id, d)); e == nil {
			return nil
		}
	}
	message, e := a.TG.Send(ctx, chat, text, DraftKeyboard(id, d))
	if e != nil {
		return e
	}
	d.CardMessageID = message
	return a.Store.UpdateDraft(id, u.ID, d)
}
func (a *App) editAmount(ctx context.Context, chat int64, u *User, st dialogue, n float64, unit string) error {
	d, e := a.Store.ClaimDraft(st.DraftID, u.ID)
	if e != nil {
		return e
	}
	if d == nil {
		_, e = a.TG.Send(ctx, chat, "Черновик сейчас обрабатывается или уже закрыт.", nil)
		return e
	}
	defer a.releaseDraft(st.DraftID, u.ID)
	if st.Index < 0 || st.Index >= len(d.Items) {
		return fmt.Errorf("неверный номер позиции")
	}
	i := d.Items[st.Index]
	if i.Locked() {
		_, e = a.TG.Send(ctx, chat, "Эту позицию нельзя менять сейчас.", nil)
		return e
	}
	if st.Kind == "portions" {
		allowed := false
		for _, s := range i.Available {
			allowed = allowed || s.ID == st.ServingID
		}
		if !allowed {
			return fmt.Errorf("порция уже неактуальна")
		}
		i.ManualServingID, i.Unit, unit = st.ServingID, "piece", ""
	}
	i.SetAmount(n, unit)
	if e = ApplyCandidate(ctx, a.FS, i, i.Chosen); e != nil {
		return e
	}
	return a.saveCard(ctx, chat, st.DraftID, u, d)
}
func (a *App) releaseDraft(id, user int64) {
	if e := a.Store.ReleaseDraft(id, user); e != nil {
		slog.Error("не удалось освободить черновик", "error", e)
	}
}
func (a *App) callback(ctx context.Context, c *Callback) error {
	u, e := a.Store.User(c.From.ID)
	if e != nil {
		return e
	}
	if u == nil || u.ID != a.Config.OwnerID && !u.Allowed {
		return a.TG.Answer(ctx, c, "Нет доступа")
	}
	if handled, e := a.menu(ctx, c, u); handled || e != nil {
		return e
	}
	id, action, arg, e := ParseCallback(c.Data)
	if e != nil {
		return a.TG.Answer(ctx, c, "Неизвестная кнопка")
	}
	d, e := a.Store.ClaimDraft(id, u.ID)
	if e != nil {
		return e
	}
	if d == nil {
		return a.TG.Answer(ctx, c, "Черновик уже неактуален или обрабатывается")
	}
	defer a.releaseDraft(id, u.ID)
	return a.handleCallback(ctx, c, u, id, action, arg, d)
}

// menu handles buttons that do not belong to an open draft.
func (a *App) menu(ctx context.Context, c *Callback, u *User) (bool, error) {
	action, arg, _ := strings.Cut(c.Data, ":")
	chat := c.Message.Chat.ID
	switch action {
	case "link", "tz", "recent", "rep", "undo":
	default:
		return false, nil
	}
	if e := a.TG.Answer(ctx, c, ""); e != nil {
		return true, e
	}
	switch action {
	case "link":
		return true, a.link(ctx, u.ID, chat)
	case "tz":
		return true, a.setTZ(ctx, u.ID, chat, arg)
	}
	if ok, e := a.linked(ctx, u, chat); e != nil || !ok {
		return true, e
	}
	switch action {
	case "recent":
		return true, a.recent(ctx, chat, u)
	case "rep":
		return true, a.repeat(ctx, chat, u, arg)
	}
	draft, e := strconv.ParseInt(arg, 10, 64)
	if e != nil || draft <= 0 {
		return true, nil
	}
	return true, a.undo(ctx, chat, u, draft, c.Message.ID)
}

// finish closes a fully written draft and offers to undo exactly these entries.
func (a *App) finish(ctx context.Context, chat, card, id int64, u *User, d *Draft) error {
	if e := a.Store.DeleteDraft(id, u.ID); e != nil {
		return e
	}
	return a.TG.Edit(ctx, chat, card, RenderWritten(d, a.today(u)), UndoKeyboard(id))
}
func (a *App) handleCallback(ctx context.Context, c *Callback, u *User, id int64, action, arg string, d *Draft) error {
	chat, card := c.Message.Chat.ID, c.Message.ID
	answer := func(s string) error { return a.TG.Answer(ctx, c, s) }
	show := func(k Keyboard) error { return a.TG.Edit(ctx, chat, card, RenderDraft(d, a.today(u)), k) }
	persist := func() error { return a.Store.UpdateDraft(id, u.ID, d) }
	switch action {
	case "x":
		written, uncertain := 0, false
		for _, i := range d.Items {
			if i.Status == "written" {
				written++
			}
			uncertain = uncertain || i.Uncertain()
		}
		if e := a.Store.DeleteDraft(id, u.ID); e != nil {
			return e
		}
		notice := cancelled
		if written > 0 || uncertain {
			notice = fmt.Sprintf("Черновик закрыт. Уже записано позиций: %d.", written)
			if written > 0 {
				notice += " Их можно удалить командой /undo."
			}
			if uncertain {
				notice += " Исход ещё одного запроса неизвестен — проверь FatSecret."
			}
		}
		if e := a.TG.Edit(ctx, chat, card, notice, Keyboard{Rows: [][]Button{}}); e != nil {
			return e
		}
		return answer("")
	case "r":
		d.ReviewPrompted = true
		if e := persist(); e != nil {
			return e
		}
		if e := a.TG.Markup(ctx, chat, card, ReviewKeyboard(id)); e != nil {
			return e
		}
		return answer("Проверь продукт, количество и КБЖУ. Повторное нажатие выполнит запись.")
	case "w":
		if d.NeedsReview && !d.ReviewPrompted {
			d.ReviewPrompted = true
			if e := persist(); e != nil {
				return e
			}
			if e := a.TG.Markup(ctx, chat, card, ReviewKeyboard(id)); e != nil {
				return e
			}
			return answer("Нужна дополнительная проверка")
		}
		if !u.Linked() {
			return answer("Сначала /link")
		}
		if e := answer(""); e != nil {
			return e
		}
		r, e := WriteDraft(ctx, a.FS, d, u, persist, func(entry string) error { return a.Store.RecordWrite(id, u.ID, d, entry) })
		if e != nil {
			return e
		}
		if r.TokenInvalid {
			if e = a.Store.InvalidateLink(u.ID); e != nil {
				return e
			}
		}
		if len(r.Failed) == 0 {
			return a.finish(ctx, chat, card, id, u, d)
		}
		return a.TG.Edit(ctx, chat, card, RenderReport(r), DraftKeyboard(id, d))
	case "e":
		d.ReviewPrompted = false
		if e := persist(); e != nil {
			return e
		}
		if e := show(EditKeyboard(id, d)); e != nil {
			return e
		}
	case "b":
		if e := show(DraftKeyboard(id, d)); e != nil {
			return e
		}
	case "m", "d":
		if arg == "" {
			var k Keyboard
			if action == "m" {
				k = MealKeyboard(id)
			} else {
				k = DateKeyboard(id)
			}
			if e := a.TG.Markup(ctx, chat, card, k); e != nil {
				return e
			}
			break
		}
		if !d.CanShift() {
			return answer("Часть позиций уже записана; дату и приём пищи теперь нельзя менять")
		}
		if action == "m" {
			if MealRU[arg] == "" {
				return answer("Неизвестный приём пищи")
			}
			d.Meal = arg
		} else {
			if e := ShiftDay(d, arg, a.tz(u)); e != nil {
				return answer("Неизвестная дата")
			}
		}
		if e := persist(); e != nil {
			return e
		}
		if e := show(DraftKeyboard(id, d)); e != nil {
			return e
		}
	case "i", "c", "g", "s", "n", "a", "u":
		parts := strings.SplitN(arg, ".", 2)
		index, e := strconv.Atoi(parts[0])
		if e != nil || index < 0 || index >= len(d.Items) {
			return answer("Позиция уже неактуальна")
		}
		i := d.Items[index]
		if i.Locked() {
			return answer("Эту позицию нельзя менять сейчас")
		}
		switch action {
		case "i":
			if e = show(ItemKeyboard(id, index, d)); e != nil {
				return e
			}
		case "a":
			if len(parts) != 2 || i.NeedsPortion {
				return answer("Кнопка уже неактуальна")
			}
			n, unit, ok := ParseAmount(parts[1])
			if !ok {
				return answer("Кнопка уже неактуальна")
			}
			i.SetAmount(n, unit)
			if e = ApplyCandidate(ctx, a.FS, i, i.Chosen); e != nil {
				return e
			}
			if e = a.saveCard(ctx, chat, id, u, d); e != nil {
				return e
			}
		case "u":
			if len(d.Items) < 2 {
				return answer("Это единственный продукт — нажми «Отмена»")
			}
			d.Items = append(d.Items[:index], d.Items[index+1:]...)
			a.setState(u.ID, dialogue{}) // a pending question may point at a shifted item
			if d.Done() {
				if e = a.finish(ctx, chat, card, id, u, d); e != nil {
					return e
				}
			} else if e = a.saveCard(ctx, chat, id, u, d); e != nil {
				return e
			}
		case "g":
			a.setState(u.ID, dialogue{Kind: "amount", DraftID: id, Index: index})
			if _, e = a.TG.Send(ctx, chat, "Пришли количество числом — например <code>150 г</code> или <code>2 шт</code>.", nil); e != nil {
				return e
			}
		case "s":
			if len(parts) != 2 || !i.NeedsPortion {
				return answer("Порция уже неактуальна")
			}
			valid := false
			for _, s := range i.Available {
				valid = valid || s.ID == parts[1]
			}
			if !valid {
				return answer("Порция уже неактуальна")
			}
			a.setState(u.ID, dialogue{Kind: "portions", DraftID: id, Index: index, ServingID: parts[1]})
			if _, e = a.TG.Send(ctx, chat, "Сколько таких порций съел? Пришли число, например 1,5.", nil); e != nil {
				return e
			}
		case "c":
			if len(parts) != 2 {
				return answer("Неизвестный кандидат")
			}
			position, e := strconv.Atoi(parts[1])
			if e != nil || position < 0 || position >= len(i.Candidates) {
				return answer("Неизвестный кандидат")
			}
			i.ManualServingID = ""
			if e = ApplyCandidate(ctx, a.FS, i, position); e != nil {
				return e
			}
			if e = a.saveCard(ctx, chat, id, u, d); e != nil {
				return e
			}
		case "n":
			if !u.Linked() {
				return answer("Сначала /link")
			}
			if i.Creatable == nil || i.Status != "pending" {
				return answer("Продукт уже создаётся или создан")
			}
			if e = answer("Создаю продукт…"); e != nil {
				return e
			}
			i.Status = "creating"
			if e = persist(); e != nil {
				return e
			}
			spec := *i.Creatable
			foodID, e := a.FS.CreateFood(ctx, u, spec)
			if e != nil {
				var fe *FSError
				if errors.As(e, &fe) {
					i.Status = "pending"
					i.Error = fe.Message
				} else {
					i.Status = "create_unknown"
					i.Error = "Исход создания неизвестен — проверь FatSecret"
				}
				if e = persist(); e != nil {
					return e
				}
				return show(DraftKeyboard(id, d))
			}
			i.Status = "pending"
			i.OwnFoodID = foodID
			i.Creatable = nil
			i.Candidates = []Candidate{{FoodID: foodID, Title: spec.Name, Description: "свой"}}
			if e = persist(); e != nil {
				return e
			}
			if d.Barcode != "" {
				if e = a.Store.BindBarcode(u.ID, d.Barcode, foodID); e != nil {
					return e
				}
			}
			if e = ApplyCandidate(ctx, a.FS, i, 0); e != nil {
				i.Error = "Продукт создан; не удалось загрузить порции. Выбери его ещё раз."
			}
			return a.saveCard(ctx, chat, id, u, d)
		}
	}
	return answer("")
}
