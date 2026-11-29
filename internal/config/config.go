package config

import (
	"fmt"
	"net"
	"os"

	"sigs.k8s.io/yaml"
)

type Rule struct {
	Match string `json:"match"` // подстрока в asr_text
	URL   string `json:"url"`   // что проиграть
	Title string `json:"title"`
	Say   string `json:"say"` // если задано — колонка говорит этот текст вместо url

	// SayFile — путь к Ogg/Opus на устройстве. Если задан, прокsi запоминает
	// stream_id этой фразы и отдаёт этот файл вместо серверного звука на /stream
	// (голос из нашего TTS). Остальные поля ответа не трогаются.
	SayFile string `json:"say_file"`

	// DropStream оставлен для старых конфигов. Отключает подмену текста в say.
	DropStream bool `json:"drop_stream"`

	// Commands — отдать колонке эти команды как есть (напр. led_animation).
	Commands []map[string]any `json:"commands"`
}

// Lapi управляет авто-включением локального API voice-agent (memory-патч гейта).
type Lapi struct {
	Enabled   bool   `json:"enabled"`    // накладывать патч при старте
	Process   string `json:"process"`    // подстрока в cmdline, по умолчанию "voice-agent"
	ModeArg   string `json:"mode_arg"`   // обязательный аргумент, по умолчанию "-mode=app"
	OffsetHex string `json:"offset_hex"` // файловое смещение гейта, по умолчанию "13d770"
	ExpectHex string `json:"expect_hex"` // ожидаемые байты (cbz), по умолчанию "40250034"
	PatchHex  string `json:"patch_hex"`  // чем заменяем (nop), по умолчанию "1f2003d5"
	WaitSec   int    `json:"wait_sec"`   // ждать появления voice-agent, по умолчанию 15
}

// MusicTrack — запись статического резолвера музыки: подстрока запроса -> URL.
type MusicTrack struct {
	Query string `json:"query"` // подстрока в запросе (после префикса), без учёта регистра
	URL   string `json:"url"`   // прямой не-DRM mp3/поток
	Title string `json:"title"`
}

// MusicMTS — сетевой резолвер МТС Музыки. Включается непустым Token.
type MusicMTS struct {
	Token   string `json:"token"`    // OAuth-токен МТС Музыки (KION)
	BaseURL string `json:"base_url"` // по умолчанию https://api.music.yandex.net
	Quality string `json:"quality"`  // lossless | nq | lq, по умолчанию lossless
	Codecs  string `json:"codecs"`   // по умолчанию mp3
	UA      string `json:"user_agent"`
	// QueueSize — размер одной порции (треков за раз) для альбома/волны,
	// по умолчанию 10. Это не общий лимит: поток докачивает следующие порции,
	// так что «Моя волна» бесконечна, а альбом играет целиком.
	QueueSize int `json:"queue_size"`
}

// MusicRadio — радиопоток с локального адреса (internal/radio), которым играют
// альбом и «Моя волна».
type MusicRadio struct {
	Listen   string `json:"listen"`    // по умолчанию 127.0.0.1:8098
	BufferMB int    `json:"buffer_mb"` // хвост потока для Range при переподключении, по умолчанию 4
	// LeadSec — на сколько секунд звука поток опережает воспроизведение (по умолчанию 5).
	// Столько же примерно доигрывает старый трек после «дальше».
	LeadSec int `json:"lead_sec"`
	// SkipPhrases — фразы «следующий трек» (точное совпадение после нормализации);
	// пока поток играет, прокси переключает трек сам и колонке ничего не отвечает.
	SkipPhrases []string `json:"skip_phrases"`
	// ReplayPhrases — текущий трек сначала, BackPhrases — предыдущий трек,
	// LikePhrases — лайк слышимому треку в МТС. Тоже только пока поток играет.
	ReplayPhrases []string `json:"replay_phrases"`
	BackPhrases   []string `json:"back_phrases"`
	LikePhrases   []string `json:"like_phrases"`
	// Feedback — отправлять в МТС, что трек волны дослушан или пропущен
	// (для рекомендаций). По умолчанию включено.
	Feedback *bool `json:"feedback"`
}

// FeedbackOn — Feedback с учётом умолчания.
func (r MusicRadio) FeedbackOn() bool { return r.Feedback == nil || *r.Feedback }

// Music — интеграция «включи X»: префиксы-триггеры + бэкенд-резолверы.
// Сначала статические Tracks, затем МТС (если задан токен).
type Music struct {
	Enabled  bool         `json:"enabled"`
	Prefixes []string     `json:"prefixes"` // по умолчанию: включи, поставь, запусти
	Tracks   []MusicTrack `json:"tracks"`   // статический резолвер
	MTS      MusicMTS     `json:"mts"`
	Radio    MusicRadio   `json:"radio"`
}

// LLM — «спроси X»: вопрос в OpenAI-совместимый API, ответ голосом через lapi.
// Работает только при включённом lapi.
type LLM struct {
	Enabled   bool     `json:"enabled"`
	APIKey    string   `json:"api_key"`
	BaseURL   string   `json:"base_url"`   // по умолчанию https://api.deepseek.com
	Model     string   `json:"model"`      // по умолчанию deepseek-flash
	Prefixes  []string `json:"prefixes"`   // по умолчанию: спроси, нейросеть
	System    string   `json:"system"`     // системный промпт; пусто — без него
	MaxTokens int      `json:"max_tokens"` // по умолчанию 500, включая рассуждения
	// ReasoningEffort — low|medium|high для думающих моделей (gpt-oss); пусто — не слать.
	ReasoningEffort string `json:"reasoning_effort"`
	// Extra — поля, которые подмешиваются в тело запроса как есть, напр.
	// thinking: {type: disabled} у GLM. Не перекрывают model и messages.
	Extra    map[string]any `json:"extra"`
	MaxChars int            `json:"max_chars"` // длина ответа голосом, по умолчанию 300
	// HistoryTurns — сколько прошлых обменов помнить в диалоге (по умолчанию 6, -1 — без истории).
	HistoryTurns int `json:"history_turns"`
	// HistoryIdleMin — через сколько минут тишины начинать новый диалог (по умолчанию 5).
	HistoryIdleMin int `json:"history_idle_min"`
	// Dialog — после ответа колонка снова слушает (команда listen), и следующая
	// фраза в окне DialogWindowSec (по умолчанию 30) идёт в LLM без префикса.
	Dialog          bool     `json:"dialog"`
	DialogWindowSec int      `json:"dialog_window_sec"`
	StopPhrases     []string `json:"stop_phrases"` // закрывают диалог
}

// Admin — HTTP-управление (/, /status, /reload). Выключено, если Listen пуст.
// Не на loopback без Password не стартует: процесс root и патчит память voice-agent.
type Admin struct {
	Listen   string `json:"listen"` // напр. 0.0.0.0:8080
	User     string `json:"user"`   // Basic auth, по умолчанию admin
	Password string `json:"password"`
	// WebDir — каталог со страницей (index.html, app.js, style.css). Пусто или
	// нет каталога — вшитая в бинарь.
	WebDir string `json:"web_dir"`
}

type Config struct {
	Listen string `json:"listen"`
	// UpstreamDNS — внешние DNS для резолва SNI в обход /etc/hosts.
	// По умолчанию 77.88.8.8, 8.8.8.8; порт :53 можно не указывать.
	UpstreamDNS        []string `json:"upstream_dns"`
	UpstreamRefreshSec int      `json:"upstream_refresh_sec"` // по умолчанию 300
	SNI                string   `json:"sni"`
	CACert             string   `json:"ca_cert"` // создаётся при первом запуске
	CAKey              string   `json:"ca_key"`
	Rules              []Rule   `json:"rules"`
	Lapi               Lapi     `json:"lapi"`  // авто-включение lapi
	Music              Music    `json:"music"` // интеграция «включи X»
	Admin              Admin    `json:"admin"` // HTTP-управление
	LLM                LLM      `json:"llm"`   // «спроси X»
	Debug              bool     `json:"debug"` // логировать каждый запрос и asr_text
	// LogFile — дублировать лог в файл (stdout демона теряется). Пусто — только stderr.
	// Ротация: при LogMaxMB (по умолчанию 5) файл уходит в <log_file>.1.
	LogFile  string `json:"log_file"`
	LogMaxMB int    `json:"log_max_mb"`
}

func Load(path string) (*Config, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("config: %w", err)
	}
	// YAML парсится через json-теги структур (sigs.k8s.io/yaml: YAML -> JSON),
	// поэтому ключи settings.yaml совпадают с прежними именами из rules.json.
	var c Config
	if err := yaml.Unmarshal(b, &c); err != nil {
		return nil, fmt.Errorf("config parse: %w", err)
	}
	c.setDefaults()
	return &c, nil
}

func (c *Config) setDefaults() {
	if c.Listen == "" {
		c.Listen = "127.0.0.1:443"
	}
	if c.SNI == "" {
		c.SNI = "vc.go.mail.ru"
	}
	if len(c.UpstreamDNS) == 0 {
		c.UpstreamDNS = []string{"77.88.8.8", "8.8.8.8"}
	}
	for i, s := range c.UpstreamDNS {
		if _, _, err := net.SplitHostPort(s); err != nil {
			c.UpstreamDNS[i] = net.JoinHostPort(s, "53")
		}
	}
	if c.Music.Radio.Listen == "" {
		c.Music.Radio.Listen = "127.0.0.1:8098"
	}
	if c.Music.Radio.LeadSec <= 0 {
		c.Music.Radio.LeadSec = 5
	}
	if c.Music.Radio.BufferMB <= 0 {
		c.Music.Radio.BufferMB = 4
	}
	if len(c.Music.Radio.SkipPhrases) == 0 {
		c.Music.Radio.SkipPhrases = []string{"дальше", "следующий", "следующий трек",
			"следующая", "следующая песня", "переключи", "пропусти", "включи следующий трек"}
	}
	if len(c.Music.Radio.ReplayPhrases) == 0 {
		c.Music.Radio.ReplayPhrases = []string{"заново", "сначала", "с начала", "трек сначала",
			"песню сначала", "включи сначала", "повтори", "повтори трек", "повтори песню"}
	}
	if len(c.Music.Radio.LikePhrases) == 0 {
		c.Music.Radio.LikePhrases = []string{"поставь лайк", "лайк", "лайкни", "лайкни трек",
			"лайкни песню", "поставь лайк треку", "поставь лайк песне", "поставь лайк этой песне",
			"нравится", "мне нравится", "мне нравится эта песня", "добавь в избранное", "добавь в любимое"}
	}
	if len(c.Music.Radio.BackPhrases) == 0 {
		c.Music.Radio.BackPhrases = []string{"назад", "верни", "предыдущий", "предыдущий трек",
			"предыдущая", "предыдущая песня", "включи предыдущий трек", "верни предыдущий трек"}
	}
	if c.LLM.HistoryTurns == 0 {
		c.LLM.HistoryTurns = 6
	}
	if c.LLM.DialogWindowSec <= 0 {
		c.LLM.DialogWindowSec = 30
	}
	if len(c.LLM.StopPhrases) == 0 {
		c.LLM.StopPhrases = []string{"хватит", "стоп", "спасибо", "всё", "все", "закончим", "пока"}
	}
	if c.LLM.HistoryIdleMin <= 0 {
		c.LLM.HistoryIdleMin = 5
	}
	if c.LLM.MaxTokens <= 0 {
		c.LLM.MaxTokens = 500
	}
	if c.LogMaxMB <= 0 {
		c.LogMaxMB = 5
	}
	if c.UpstreamRefreshSec <= 0 {
		c.UpstreamRefreshSec = 300
	}
	if c.CACert == "" {
		c.CACert = "ca-cert.pem"
	}
	if c.CAKey == "" {
		c.CAKey = "ca-key.pem"
	}
}
