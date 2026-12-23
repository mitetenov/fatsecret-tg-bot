package fsbot

import (
	"fmt"
	"html"
	"strconv"
	"strings"
	"time"
)

type Button struct {
	Text string `json:"text"`
	Data string `json:"callback_data,omitempty"`
	URL  string `json:"url,omitempty"`
}
type Keyboard struct {
	Rows [][]Button `json:"inline_keyboard"`
}

func button(id int64, action, arg, text string) Button {
	return Button{Text: text, Data: fmt.Sprintf("%d:%s:%s", id, action, arg)}
}
func ParseCallback(data string) (int64, string, string, error) {
	parts := strings.SplitN(data, ":", 3)
	if len(parts) != 3 {
		return 0, "", "", fmt.Errorf("неизвестная кнопка")
	}
	id, e := strconv.ParseInt(parts[0], 10, 64)
	if e != nil || id <= 0 || len(parts[1]) != 1 || !strings.Contains("wexicgmdbnrsau", parts[1]) {
		return 0, "", "", fmt.Errorf("неизвестная кнопка")
	}
	return id, parts[1], parts[2], nil
}
func DraftKeyboard(id int64, d *Draft) Keyboard {
	text, action := "✅ Записать", "w"
	if d.NeedsReview {
		text, action = "⚠️ Проверить", "r"
	}
	for _, i := range d.Items {
		if (i.Status == "unknown" || i.Status == "writing") && i.EntryWrite != nil {
			text, action = "🔎 Проверить", "w"
			break
		}
	}
	k := Keyboard{}
	single := len(d.Items) == 1
	if single && d.Items[0].AskAmount {
		k.Rows = [][]Button{{button(id, "e", "", "✏️ Изменить"), button(id, "x", "", "❌ Отмена")}}
	} else {
		k.Rows = [][]Button{{button(id, action, "", text), button(id, "e", "", "✏️ Изменить"), button(id, "x", "", "❌ Отмена")}}
	}
	if single {
		if row := amountButtons(id, 0, d.Items[0]); row != nil {
			k.Rows = append([][]Button{row}, k.Rows...)
		}
	}
	for p, i := range d.Items {
		arg := strconv.Itoa(p)
		if i.Creatable != nil && (i.Status == "pending" || i.Status == "") && (i.FoodID == "" || i.Mismatch != nil) {
			k.Rows = append(k.Rows, []Button{button(id, "n", arg, "➕ Создать «"+short(i.Name, 24)+"»")})
		}
		if i.NeedsPortion {
			k.Rows = append(k.Rows, []Button{button(id, "i", arg, fmt.Sprintf("⚖️ Выбрать порцию для %d", p+1))})
		}
	}
	return k
}

// amountButtons are the usual weights, so that most cards need no typing.
func amountButtons(id int64, p int, i *Item) []Button {
	if i.Locked() || i.FoodID == "" || i.NeedsPortion {
		return nil
	}
	values, unit, suffix := []float64{50, 100, 150}, "g", " г"
	switch {
	case i.ManualServingID != "" || i.Unit == "piece" && !i.PieceGuess:
		values, unit, suffix = []float64{1, 2, 3}, "", " шт"
	case i.Unit == "ml" || strings.HasSuffix(i.Portion, " ml"):
		values, unit, suffix = []float64{200, 330, 500}, "ml", " мл"
	}
	row := []Button{}
	for _, v := range values {
		text := fmt.Sprintf("%g%s", v, suffix)
		if !i.AskAmount && !i.PieceGuess && i.Amount == v {
			text = "• " + text
		}
		row = append(row, button(id, "a", fmt.Sprintf("%d.%g%s", p, v, unit), text))
	}
	return append(row, button(id, "g", strconv.Itoa(p), "Другое"))
}
func UndoKeyboard(id int64) Keyboard {
	return Keyboard{[][]Button{{{Text: "↩️ Отменить", Data: fmt.Sprintf("undo:%d", id)}}}}
}
func ReviewKeyboard(id int64) Keyboard {
	return Keyboard{[][]Button{{button(id, "w", "", "⚠️ Записать всё равно")}, {button(id, "e", "", "✏️ Изменить"), button(id, "x", "", "❌ Отмена")}}}
}
func EditKeyboard(id int64, d *Draft) Keyboard {
	k := Keyboard{}
	for p, i := range d.Items {
		k.Rows = append(k.Rows, []Button{button(id, "i", strconv.Itoa(p), fmt.Sprintf("%d. %s", p+1, short(i.Name, 28)))})
	}
	k.Rows = append(k.Rows, []Button{button(id, "m", "", "🍽 Приём пищи"), button(id, "d", "", "📅 Дата")}, []Button{button(id, "b", "", "← Назад")})
	return k
}
func ItemKeyboard(id int64, p int, d *Draft) Keyboard {
	k := Keyboard{}
	i := d.Items[p]
	if row := amountButtons(id, p, i); row != nil {
		k.Rows = append(k.Rows, row)
	}
	for _, s := range i.Available {
		k.Rows = append(k.Rows, []Button{button(id, "s", fmt.Sprintf("%d.%s", p, s.ID), "⚖️ "+short(s.Description, 35))})
	}
	for c, v := range i.Candidates[:min(5, len(i.Candidates))] {
		mark := ""
		if c == i.Chosen {
			mark = "• "
		}
		k.Rows = append(k.Rows, []Button{button(id, "c", fmt.Sprintf("%d.%d", p, c), mark+short(v.Title, 40))})
	}
	if len(d.Items) > 1 {
		k.Rows = append(k.Rows, []Button{button(id, "u", strconv.Itoa(p), "🗑 Убрать из карточки")})
	}
	k.Rows = append(k.Rows, []Button{button(id, "e", "", "← Назад")})
	return k
}
func MealKeyboard(id int64) Keyboard {
	k := Keyboard{}
	for _, meal := range Meals {
		k.Rows = append(k.Rows, []Button{button(id, "m", meal, MealRU[meal])})
	}
	k.Rows = append(k.Rows, []Button{button(id, "e", "", "← Назад")})
	return k
}
func DateKeyboard(id int64) Keyboard {
	return Keyboard{[][]Button{{button(id, "d", "today", "Сегодня")}, {button(id, "d", "yesterday", "Вчера")}, {button(id, "e", "", "← Назад")}}}
}

var months = []string{"января", "февраля", "марта", "апреля", "мая", "июня", "июля", "августа", "сентября", "октября", "ноября", "декабря"}

// dayLabel names a diary day the way people do, relative to the user's current day.
func dayLabel(day, today string) string {
	d, e := time.Parse(time.DateOnly, day)
	t, e2 := time.Parse(time.DateOnly, today)
	if e != nil || e2 != nil {
		return day
	}
	switch t.Sub(d) {
	case 0:
		return "сегодня"
	case 24 * time.Hour:
		return "вчера"
	}
	return fmt.Sprintf("%d %s", d.Day(), months[d.Month()-1])
}
func unitRU(s string) string {
	for _, u := range [][2]string{{"g", "г"}, {"ml", "мл"}, {"piece", "шт"}} {
		if before, ok := strings.CutSuffix(s, u[0]); ok && (before == "" || strings.HasSuffix(before, " ")) {
			return before + u[1]
		}
	}
	return s
}

// RenderWritten is the final report: what, how much and where it went.
func RenderWritten(d *Draft, today string) string {
	lines := []string{fmt.Sprintf("✅ <b>Записал: %s, %s</b>", MealRU[d.Meal], dayLabel(d.Day, today))}
	total, count := 0.0, 0
	for _, i := range d.Items {
		if i.Status == "written" {
			lines = append(lines, fmt.Sprintf("• %s — %s, %.0f ккал", html.EscapeString(i.Label()), html.EscapeString(unitRU(i.Portion)), i.Kcal))
			total += i.Kcal
			count++
		}
	}
	if count > 1 {
		lines = append(lines, fmt.Sprintf("Итого: %.0f ккал", total))
	}
	return strings.Join(lines, "\n")
}
func RenderDraft(d *Draft, today string) string {
	lines := []string{}
	total, asking := 0.0, false
	for p, i := range d.Items {
		name := html.EscapeString(i.Name)
		prefix := ""
		if len(d.Items) > 1 {
			prefix = fmt.Sprintf("%d. ", p+1)
		}
		switch {
		case i.Status == "undone":
			lines = append(lines, prefix+"<b>"+name+"</b> — ↩️ удалено из дневника")
		case i.Uncertain():
			lines = append(lines, prefix+"<b>"+name+"</b> — ⚠️ исход предыдущего запроса неизвестен; проверь FatSecret")
		case i.NeedsPortion:
			lines = append(lines, fmt.Sprintf("%s<b>%s</b>\n    ⚖️ В базе нет веса этого продукта. Выбери порцию кнопкой ниже и напиши, сколько их было.", prefix, html.EscapeString(i.Label())))
		case i.FoodID == "":
			if s := i.Creatable; s != nil {
				scale := i.Amount / 100
				kcal := round(s.Kcal*scale, 1)
				total += kcal
				origin := "с этикетки"
				if i.Source != "" {
					origin = "источник: " + html.EscapeString(i.Source)
				}
				basis := "100 г"
				if s.BasisUnit == "ml" {
					basis = "100 мл"
				}
				lines = append(lines, fmt.Sprintf("%s<b>%s</b> — %g %s · в базе FatSecret нет, %s\n    %g ккал · Б %g · Ж %g · У %g\n    данные с этикетки на %s\n    ➕ создай продукт кнопкой ниже, иначе пункт не запишется", prefix, name, i.Amount, unitRU(i.Unit), origin, kcal, round(s.Protein*scale, 1), round(s.Fat*scale, 1), round(s.Carbs*scale, 1), basis))
			} else {
				lines = append(lines, prefix+"<b>"+name+"</b> — "+html.EscapeString(first(i.Error, "не нашёл в базе FatSecret")))
			}
		case i.AskAmount:
			asking = true
			lines = append(lines, fmt.Sprintf("%s<b>%s</b>\n    %s: %g ккал · Б %g · Ж %g · У %g", prefix, html.EscapeString(i.Label()), html.EscapeString(unitRU(i.Portion)), i.Kcal, i.Protein, i.Fat, i.Carbs))
		default:
			total += i.Kcal
			mark := ""
			if i.Status == "written" {
				mark = "✅ уже записано · "
			}
			line := fmt.Sprintf("%s%s<b>%s</b> — %s\n    %g ккал · Б %g · Ж %g · У %g", prefix, mark, html.EscapeString(i.Label()), html.EscapeString(unitRU(i.Portion)), i.Kcal, i.Protein, i.Fat, i.Carbs)
			if i.Mismatch != nil {
				basis := "г"
				if i.LabelBasis == "ml" {
					basis = "мл"
				}
				line += fmt.Sprintf("\n    ⚠️ на этикетке %g ккал/100 %s — расхождение %.0f%%, похоже, это другой продукт", i.LabelKcal, basis, *i.Mismatch*100)
			}
			if i.PieceGuess {
				line += "\n    ⚠️ не знаю вес одной штуки, посчитал порциями из базы — пришли вес, например «150 г»"
			}
			lines = append(lines, line)
		}
	}
	when := MealRU[d.Meal] + ", " + dayLabel(d.Day, today)
	if asking {
		return strings.Join(append(lines, "\n<b>Сколько съел?</b> Нажми кнопку или напиши, например «40 г».", "Запишу: "+when), "\n")
	}
	lines = append(lines, fmt.Sprintf("\n<b>Итого: %.0f ккал</b> · %s", total, when))
	if d.NeedsReview {
		lines = append(lines, "⚠️ Не уверен, что понял верно: проверь продукт и количество.")
	}
	return strings.Join(lines, "\n")
}

const StartText = `Привет! Пришли мне текст, фото или штрих-код того, что съел, — запишу в твой дневник FatSecret.

Для начала привяжи аккаунт, это минута.`
const HelpText = `Пришли, что съел, — покажу карточку и запишу в FatSecret после твоего подтверждения.

<b>Как можно</b>
• Текстом: «творог 5% 200 г и овсянка 60 г»
• Фото еды или упаковки
• Фото штрих-кода или цифры под ним, можно сразу с весом: «40 г»
• Повторить недавнее: /recent

<b>Поправить карточку</b>
Кнопками или словами: «не 200, а 150», «убери овсянку», «это был ужин».

Нет продукта в базе — пришли фото этикетки, создам его в твоём аккаунте.

/undo — отменить последнюю запись, /tz — часовой пояс, /link — сменить аккаунт`
const cancelled = "Отменил, в дневник ничего не пошло."

var linkKeyboard = Keyboard{[][]Button{{{Text: "🔗 Привязать FatSecret", Data: "link"}}}}
var recentKeyboard = Keyboard{[][]Button{{{Text: "🕘 Повторить недавнее", Data: "recent"}}}}
var timezones = [][2]string{{"Москва", "Europe/Moscow"}, {"Тбилиси", "Asia/Tbilisi"}, {"Ереван", "Asia/Yerevan"}, {"Алматы", "Asia/Almaty"}, {"Екатеринбург", "Asia/Yekaterinburg"}, {"Новосибирск", "Asia/Novosibirsk"}, {"Белград", "Europe/Belgrade"}, {"Берлин", "Europe/Berlin"}}

func timezoneKeyboard() Keyboard {
	k := Keyboard{}
	for p := 0; p < len(timezones); p += 2 {
		row := []Button{}
		for _, tz := range timezones[p:min(p+2, len(timezones))] {
			row = append(row, Button{Text: tz[0], Data: "tz:" + tz[1]})
		}
		k.Rows = append(k.Rows, row)
	}
	return k
}

const Attribution = `Данные о продуктах и дневник — <b>fatsecret</b>.
Powered by fatsecret · https://platform.fatsecret.com

Точную формулировку атрибуции нужно сверить с Terms and Conditions FatSecret — пока здесь заглушка.`
const BarcodeUnknown = `Не нашёл этот штрих-код ни в FatSecret, ни в Open Food Facts, ни в интернете.

Пришли фото таблицы пищевой ценности (можно то же самое, если она на нём видна). Прочитаю КБЖУ, предложу создать продукт в твоём аккаунте и запомню код: в следующий раз хватит сканирования.`
