package fsbot

const textPrompt = `Ты разбираешь короткие реплики о съеденной еде на русском языке.
Верни JSON: {"kind":"text","items":[...]}.
Одна реплика — один приём пищи в один день. Укажи общий meal и date_hint для
всех продуктов, если человек назвал приём пищи или дату.
На каждый продукт — объект: query_en (короткий английский поисковый запрос для базы
продуктов США, без брендов, если бренд не назван), name_ru (как сказал человек),
amount (число), unit ("g", "ml" или "piece"), meal (breakfast/lunch/dinner/other,
только если человек назвал приём пищи явно), date_hint ("yesterday", только если
человек сказал «вчера»).
confidence — число 0..1: насколько уверенно определены продукт и количество.
Если количество не названо — оцени типичную порцию и снизь confidence.
Штучные продукты переводи в граммы, если знаешь типичный вес: «2 яйца» → 110 g.
Для славянских продуктов, у которых нет точного английского аналога, давай
транслитерацию: «творог» → "tvorog", «кефир» → "kefir", «ряженка» → "ryazhenka".
В базе такие продукты есть именно под транслитерацией, а перевод по смыслу
(«cottage cheese») даёт другой продукт с другими БЖУ.
Отвечай только JSON, без пояснений.`

const platePrompt = `На фото еда или напиток. Определи блюда и оцени вес каждого в граммах.
Если это упаковка, банка или бутылка с напечатанным объёмом либо массой нетто
(«450 ml», «160g», «0,5 л») — бери это число как amount, а не оценивай на глаз:
напечатанное всегда точнее.
Верни JSON: {"kind":"plate","items":[...]}, где на каждое блюдо — объект с полями
query_en (короткий английский поисковый запрос для базы продуктов США), name_ru
(название по-русски), amount (граммы, число), unit ("g").
confidence — число 0..1; снижай его при неоднозначном блюде или приблизительном весе.
Оценивай вес по видимому объёму; лучше приблизительно, чем пропустить блюдо.
Отвечай только JSON, без пояснений.`

const labelPrompt = `На фото упаковка продукта. Прочитай бренд, название и таблицу
пищевой ценности.
Верни JSON: {"kind":"label","items":[{...}]} с одним объектом:
query_en (бренд и название по-английски для поиска в базе продуктов),
amount — напечатанные на упаковке масса нетто или объём («160g» → 160, «450 ml» → 450);
только если их не видно, ставь 100.
name_ru — название по-русски или по-английски. На многих упаковках есть английская
строка рядом с местной («TUNA SALAD WITH BEANS» под грузинским текстом) — бери её.
Если её нет, переведи название на русский. Не оставляй название грузинским, греческим
или армянским: оно попадёт в дневник питания навсегда и станет нечитаемым.
brand (бренд как на упаковке, латиницей), confidence — число 0..1,
unit ("g" для веса, "ml" для объёма),
nutrition_basis — "100g" или "100ml" ровно как на этикетке;
kcal_per_100, protein_per_100, fat_per_100, carbs_per_100 — числа на эту базу.
Если таблица дана на порцию, а не на 100 г, пересчитай сам.
Указывай КБЖУ только если уверенно прочитал все четыре числа: неполные данные хуже
отсутствующих, по ним будет создан неверный продукт.
Отвечай только JSON, без пояснений.`

const classifyPrompt = `На фото еда или упаковка продукта?
Ответь одним словом: plate — если приготовленная еда, напиток или блюдо;
label — если упаковка, этикетка, таблица пищевой ценности или штрих-код.`

const barcodePrompt = `Найди товар со штрих-кодом {barcode}.
Название дай по-русски или по-английски — оно попадёт в дневник питания навсегда;
не оставляй его на языке сайта-источника.
Верни только JSON: {{"found": true/false, "name": "название", "brand": "бренд",
"nutrition_basis": "100g" или "100ml", "kcal_per_100": число,
"protein_per_100": число, "fat_per_100": число, "carbs_per_100": число,
"confidence": число 0..1,
"source": "домен, откуда взяты данные"}}
Если данных нет — {{"found": false}}. Не выдумывай числа: без источника ставь false.`

const translatePrompt = `Название продукта из базы: {name}
Бренд: {brand}
Верни только JSON: {{"name": "...", "brand": "..."}} — по-русски или по-английски.
Бренд пиши латиницей. Ничего не добавляй от себя: это перевод, а не описание.`

const revisePrompt = `У пользователя открыта карточка с ещё не записанной едой, она в конце.
Реплика — либо правка этой карточки, либо новая еда.
Если это правка, верни вместо обычного ответа {"kind":"edit"} и только нужные поля:
- edits — список изменений. item — номер строки карточки, action:
  "amount" — другое количество: amount и unit («не 200, а 150», «творога было 150 г»);
  "remove" — убрать строку («убери овсянку», «без хлеба»);
  "replace" — это другой продукт: query_en и name_ru, amount, если назван («не творог, а сыр»);
- items — что добавить в эту же карточку, в обычном формате («и ещё яблоко», «добавь чай»);
- meal — breakfast/lunch/dinner/other, если поправили приём пищи («это был ужин»);
- date_hint — "today" или "yesterday", если поправили день («это вчера»).
Если количество названо долей или словами («половину», «две ложки»), посчитай его.
Если назван самостоятельный приём еды без связи с карточкой — это новая еда:
верни обычный ответ с "kind":"text". Не меняй то, о чём не сказано.
Карточка:
`

const utteranceSchemaJSON = `{"name": "meal_or_edit", "strict": true, "schema": {"type": "object", "properties": {"kind": {"type": "string", "enum": ["text", "edit"]}, "items": {"type": "array", "items": {"type": "object", "properties": {"query_en": {"type": "string"}, "name_ru": {"type": "string"}, "amount": {"type": "number"}, "unit": {"type": "string", "enum": ["g", "ml", "piece"]}, "meal": {"type": "string"}, "date_hint": {"type": "string"}, "brand": {"type": "string"}, "confidence": {"type": "number"}, "nutrition_basis": {"type": "string", "enum": ["100g", "100ml"]}, "kcal_per_100": {"type": "number"}, "protein_per_100": {"type": "number"}, "fat_per_100": {"type": "number"}, "carbs_per_100": {"type": "number"}, "kcal_100g": {"type": "number"}, "protein_100g": {"type": "number"}, "fat_100g": {"type": "number"}, "carbs_100g": {"type": "number"}}, "required": ["query_en", "name_ru", "amount", "unit"], "additionalProperties": false}}, "meal": {"type": "string"}, "date_hint": {"type": "string"}, "edits": {"type": "array", "items": {"type": "object", "properties": {"item": {"type": "integer"}, "action": {"type": "string", "enum": ["amount", "remove", "replace"]}, "amount": {"type": "number"}, "unit": {"type": "string", "enum": ["g", "ml", "piece"]}, "query_en": {"type": "string"}, "name_ru": {"type": "string"}}, "required": ["item", "action"], "additionalProperties": false}}}, "required": ["kind"], "additionalProperties": false}}`

const recognitionSchemaJSON = `{"name": "recognized_meal", "strict": true, "schema": {"type": "object", "properties": {"kind": {"type": "string", "enum": ["text", "plate", "label"]}, "barcode": {"type": "string"}, "items": {"type": "array", "items": {"type": "object", "properties": {"query_en": {"type": "string"}, "name_ru": {"type": "string"}, "amount": {"type": "number"}, "unit": {"type": "string", "enum": ["g", "ml", "piece"]}, "meal": {"type": "string"}, "date_hint": {"type": "string"}, "brand": {"type": "string"}, "confidence": {"type": "number"}, "nutrition_basis": {"type": "string", "enum": ["100g", "100ml"]}, "kcal_per_100": {"type": "number"}, "protein_per_100": {"type": "number"}, "fat_per_100": {"type": "number"}, "carbs_per_100": {"type": "number"}, "kcal_100g": {"type": "number"}, "protein_100g": {"type": "number"}, "fat_100g": {"type": "number"}, "carbs_100g": {"type": "number"}}, "required": ["query_en", "name_ru", "amount", "unit"], "additionalProperties": false}}}, "required": ["kind", "items"], "additionalProperties": false}}`
