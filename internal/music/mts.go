package music

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math/rand"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

// MTS Музыка (бывш. KION Music) — API Яндекс.Музыки с токеном ya_token с
// music.mts.ru (старый прокси music.mts.ru/ya_proxy_api отдаёт 404). Протокол взят
// из github.com/trudenboy/ma-provider-kion-music: поиск /search, затем подписанный
// /get-file-info с transports=raw отдаёт прямую не-DRM ссылку на CDN.
const (
	MTSDefaultBaseURL = "https://api.music.yandex.net"
	mtsClientHeader   = "YandexMusicAndroid/24023621"
	mtsSignKey        = "p93jhgh689SBReK6ghtw62" // ключ Android-клиента, парный mtsClientHeader
	mtsUserAgent      = "Yandex-Music-API"       // как у библиотеки yandex-music из референса
)

// mtsHTTP не ходит по редиректам: на 302 API отдаёт страницу капчи, а не данные.
var mtsHTTP = &http.Client{
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

// MTS резолвит запрос через API МТС Музыки: трек (первый в поиске), альбом
// или «Моя волна». Альбом и волна отдаются страницами по Limit треков; поток
// (internal/radio) докачивает следующие по токену Page.Next (альбом целиком,
// волна — бесконечно), поэтому наперёд резолвим только одну страницу.
type MTS struct {
	Token   string
	BaseURL string
	Quality string // lossless | nq | lq
	Codecs  string // через запятую, порядок = приоритет; mp3 — самый совместимый с колонкой
	UA      string
	Limit   int // размер одной страницы очереди (треков за раз), не общий лимит
	HTTP    *http.Client
	Timeout time.Duration
	now     func() time.Time

	uidMu sync.Mutex
	uid   string // владелец токена, для /users/{uid}/…; кэш после первого запроса
}

// MTSDefaultLimit — размер страницы по умолчанию: ссылки на CDN подписаны и живут
// недолго, поэтому резолвим по одной странице, а не весь плейлист сразу.
const MTSDefaultLimit = 10

func NewMTS(token string) *MTS {
	return &MTS{
		Token:   token,
		BaseURL: MTSDefaultBaseURL,
		Quality: "lossless", // с codecs=mp3 даёт mp3 320
		Codecs:  "mp3",
		UA:      mtsUserAgent,
		Limit:   MTSDefaultLimit,
		HTTP:    mtsHTTP,
		Timeout: 5 * time.Second,
		now:     time.Now,
	}
}

func (m *MTS) Resolve(req Request) (Page, error) {
	ctx, cancel := context.WithTimeout(context.Background(), m.Timeout)
	defer cancel()

	var (
		tracks []mtsTrack
		next   string
		err    error
	)
	switch req.Kind {
	case KindAlbum:
		tracks, next, err = m.album(ctx, req.Text, 0)
	case KindWave:
		tracks, next, err = m.wave(ctx, "")
	case KindLikes:
		var seed int64
		if req.Shuffle {
			seed = m.now().UnixNano()&0x7fffffff | 1 // 0 = без перемешивания
		}
		tracks, next, err = m.likes(ctx, 0, seed)
	case KindPage:
		tracks, next, err = m.page(ctx, req.Text)
	default:
		tracks, err = m.searchTrack(ctx, req.Text)
	}
	if err != nil {
		return Page{}, err
	}
	resolved, err := m.resolveAll(ctx, tracks)
	if err != nil {
		return Page{}, err
	}
	return Page{Tracks: resolved, Next: next}, nil
}

// page продолжает альбом, волну или избранное по токену из Page.Next:
// «album:<id>:<offset>», «wave» / «wave:<lastTrackId>», «likes:<offset>:<seed>».
func (m *MTS) page(ctx context.Context, token string) (tracks []mtsTrack, next string, err error) {
	kind, arg, _ := strings.Cut(token, ":")
	switch kind {
	case "wave":
		return m.wave(ctx, arg) // arg = id последнего трека (может быть пуст)
	case "album":
		id, offStr, _ := strings.Cut(arg, ":")
		off, _ := strconv.Atoi(offStr)
		return m.album(ctx, "#"+id, off) // «#id» — пропускаем поиск, альбом известен
	case "likes":
		offStr, seedStr, _ := strings.Cut(arg, ":")
		off, _ := strconv.Atoi(offStr)
		seed, _ := strconv.ParseInt(seedStr, 10, 64)
		return m.likes(ctx, off, seed)
	}
	return nil, "", ErrNoMatch
}

type mtsTrack struct {
	ID      json.RawMessage `json:"id"`
	Title   string          `json:"title"`
	Artists []struct {
		Name string `json:"name"`
	} `json:"artists"`
	Available *bool  `json:"available"`
	batch     string // batchId порции волны, из которой трек
}

func (t mtsTrack) id() string { return strings.Trim(string(t.ID), `"`) }

// playable: есть id и трек не помечен недоступным (нет прав/снят с каталога).
func (t mtsTrack) playable() bool {
	return t.id() != "" && (t.Available == nil || *t.Available)
}

func (t mtsTrack) title() string {
	names := make([]string, 0, len(t.Artists))
	for _, a := range t.Artists {
		names = append(names, a.Name)
	}
	if len(names) == 0 {
		return t.Title
	}
	return strings.Join(names, ", ") + " — " + t.Title
}

func (m *MTS) search(ctx context.Context, typ, text string, out any) error {
	q := url.Values{
		"text":      {text},
		"type":      {typ},
		"page":      {"0"},
		"nocorrect": {"false"},
	}
	if err := m.get(ctx, "/search", q, out); err != nil {
		return fmt.Errorf("mts: search %s: %w", typ, err)
	}
	return nil
}

func (m *MTS) searchTrack(ctx context.Context, text string) ([]mtsTrack, error) {
	var res struct {
		Tracks *struct {
			Results []mtsTrack `json:"results"`
		} `json:"tracks"`
	}
	if err := m.search(ctx, "track", text, &res); err != nil {
		return nil, err
	}
	if res.Tracks == nil || len(res.Tracks.Results) == 0 || res.Tracks.Results[0].id() == "" {
		return nil, ErrNoMatch
	}
	return res.Tracks.Results[:1], nil
}

// album отдаёт страницу альбома с offset. text — поисковый запрос, либо «#<id>»
// если альбом уже известен (продолжение). Next не пуст, пока в альбоме есть ещё треки.
func (m *MTS) album(ctx context.Context, text string, offset int) (tracks []mtsTrack, next string, err error) {
	id, ok := strings.CutPrefix(text, "#")
	if !ok {
		var found struct {
			Albums *struct {
				Results []struct {
					ID json.RawMessage `json:"id"`
				} `json:"results"`
			} `json:"albums"`
		}
		if err := m.search(ctx, "album", text, &found); err != nil {
			return nil, "", err
		}
		if found.Albums == nil || len(found.Albums.Results) == 0 {
			return nil, "", ErrNoMatch
		}
		id = strings.Trim(string(found.Albums.Results[0].ID), `"`)
	}
	if id == "" {
		return nil, "", ErrNoMatch
	}
	var alb struct {
		Volumes [][]mtsTrack `json:"volumes"`
	}
	if err := m.get(ctx, "/albums/"+url.PathEscape(id)+"/with-tracks", nil, &alb); err != nil {
		return nil, "", fmt.Errorf("mts: album %s: %w", id, err)
	}
	var all []mtsTrack
	for _, vol := range alb.Volumes {
		for _, t := range vol {
			if t.playable() {
				all = append(all, t)
			}
		}
	}
	if offset >= len(all) {
		return nil, "", ErrNoMatch
	}
	limit := m.pageSize()
	end := min(offset+limit, len(all))
	if end < len(all) {
		next = fmt.Sprintf("album:%s:%d", id, end)
	}
	return all[offset:end], next, nil
}

// wave — порция станции «Моя волна» (rotor user:onyourwave). lastID — id трека,
// после которого продолжаем (чтобы станция не повторяла). Next всегда непуст:
// волна бесконечна.
func (m *MTS) wave(ctx context.Context, lastID string) (tracks []mtsTrack, next string, err error) {
	var res struct {
		BatchID  string `json:"batchId"`
		Sequence []struct {
			Track mtsTrack `json:"track"`
		} `json:"sequence"`
	}
	q := url.Values{"settings2": {"true"}}
	if lastID != "" {
		q.Set("queue", lastID)
	}
	if err := m.get(ctx, "/rotor/station/"+waveStation+"/tracks", q, &res); err != nil {
		return nil, "", fmt.Errorf("mts: wave: %w", err)
	}
	out := make([]mtsTrack, 0, len(res.Sequence))
	for _, s := range res.Sequence {
		if !s.Track.playable() || s.Track.id() == lastID {
			continue // пропускаем точный повтор предыдущего последнего трека
		}
		if len(out) == m.pageSize() {
			break
		}
		s.Track.batch = res.BatchID
		out = append(out, s.Track)
	}
	if len(out) == 0 {
		return nil, "", ErrNoMatch
	}
	return out, "wave:" + out[len(out)-1].id(), nil
}

// likes — страница «Мне нравится» с offset: от новых к старым, либо перемешанная
// по seed (seed != 0; тот же seed на каждой странице даёт тот же порядок).
// Список id перечитывается на каждой странице: лайк посреди прослушивания
// сдвинет offset на один трек. Next не пуст, пока в избранном есть ещё треки.
func (m *MTS) likes(ctx context.Context, offset int, seed int64) (tracks []mtsTrack, next string, err error) {
	uid, err := m.userID(ctx)
	if err != nil {
		return nil, "", fmt.Errorf("mts: likes: uid: %w", err)
	}
	var lib struct {
		Library struct {
			Tracks []struct {
				ID      string `json:"id"`
				AlbumID string `json:"albumId"`
			} `json:"tracks"`
		} `json:"library"`
	}
	if err := m.get(ctx, "/users/"+url.PathEscape(uid)+"/likes/tracks", nil, &lib); err != nil {
		return nil, "", fmt.Errorf("mts: likes: %w", err)
	}
	ids := make([]string, 0, len(lib.Library.Tracks))
	for _, t := range lib.Library.Tracks {
		if t.ID == "" {
			continue
		}
		if t.AlbumID != "" {
			ids = append(ids, t.ID+":"+t.AlbumID)
		} else {
			ids = append(ids, t.ID)
		}
	}
	if seed != 0 {
		rand.New(rand.NewSource(seed)).Shuffle(len(ids), func(i, j int) { ids[i], ids[j] = ids[j], ids[i] })
	}
	// Недоступные треки выпадают, поэтому добираем страницы, пока не наберём
	// хоть что-то: пустая страница посреди избранного оборвала бы поток.
	for offset < len(ids) && len(tracks) == 0 {
		end := min(offset+m.pageSize(), len(ids))
		var got []mtsTrack
		if err := m.post(ctx, "/tracks", url.Values{"track-ids": {strings.Join(ids[offset:end], ",")}}, &got); err != nil {
			return nil, "", fmt.Errorf("mts: likes tracks: %w", err)
		}
		for _, t := range got {
			if t.playable() {
				tracks = append(tracks, t)
			}
		}
		offset = end
	}
	if len(tracks) == 0 {
		return nil, "", ErrNoMatch
	}
	if offset < len(ids) {
		next = fmt.Sprintf("likes:%d:%d", offset, seed)
	}
	return tracks, next, nil
}

func (m *MTS) pageSize() int {
	if m.Limit <= 0 {
		return MTSDefaultLimit
	}
	return m.Limit
}

// resolveAll параллельно получает прямые ссылки, сохраняя порядок. Треки, для
// которых ссылку получить не удалось (DRM, ошибка), выпадают из очереди;
// если не удалось ни одного — возвращается первая ошибка.
func (m *MTS) resolveAll(ctx context.Context, tracks []mtsTrack) ([]Track, error) {
	if len(tracks) == 0 {
		return nil, ErrNoMatch
	}
	urls := make([]string, len(tracks))
	errs := make([]error, len(tracks))
	var wg sync.WaitGroup
	for i, t := range tracks {
		wg.Add(1)
		go func() {
			defer wg.Done()
			urls[i], errs[i] = m.fileURL(ctx, t.id())
		}()
	}
	wg.Wait()

	out := make([]Track, 0, len(tracks))
	var firstErr error
	for i, t := range tracks {
		if errs[i] != nil {
			if firstErr == nil {
				firstErr = fmt.Errorf("mts: track %s: %w", t.id(), errs[i])
			}
			continue
		}
		out = append(out, Track{URL: urls[i], Title: t.title(), ID: t.id(), Batch: t.batch})
	}
	if len(out) == 0 {
		return nil, firstErr
	}
	return out, nil
}

type mtsFileInfo struct {
	DownloadInfo struct {
		URL   string `json:"url"`
		Codec string `json:"codec"`
		Key   string `json:"key"`
	} `json:"downloadInfo"`
}

func (m *MTS) fileURL(ctx context.Context, trackID string) (string, error) {
	const transport = "raw"
	ts := strconv.FormatInt(m.now().Unix(), 10)
	q := url.Values{
		"ts":         {ts},
		"trackId":    {trackID},
		"quality":    {m.Quality},
		"codecs":     {m.Codecs},
		"transports": {transport},
		"sign":       {fileInfoSign(ts, trackID, m.Quality, m.Codecs, transport)},
	}
	var res mtsFileInfo
	if err := m.get(ctx, "/get-file-info", q, &res); err != nil {
		return "", fmt.Errorf("get-file-info: %w", err)
	}
	di := res.DownloadInfo
	if di.URL == "" {
		return "", fmt.Errorf("get-file-info: пустой url")
	}
	if di.Key != "" {
		return "", fmt.Errorf("get-file-info: зашифрованный поток (%s), колонка не сыграет", di.Codec)
	}
	return di.URL, nil
}

// fileInfoSign: HMAC-SHA256(ts+trackId+quality+codecs без запятых+transports),
// base64 без паддинга.
func fileInfoSign(ts, trackID, quality, codecs, transport string) string {
	mac := hmac.New(sha256.New, []byte(mtsSignKey))
	mac.Write([]byte(ts + trackID + quality + strings.ReplaceAll(codecs, ",", "") + transport))
	return base64.RawStdEncoding.EncodeToString(mac.Sum(nil))
}

// waveStation — станция «Моей волны» в rotor API.
const waveStation = "user:onyourwave"

// waveFrom — источник в radioStarted; как у ma-provider-kion-music.
const waveFrom = "KionMusicDesktopAppWindows"

// Report шлёт обратную связь по треку волны: бэкенд учитывает её в следующих
// порциях (меньше повторов и пропущенного).
func (m *MTS) Report(ev PlayEvent) error {
	ctx, cancel := context.WithTimeout(context.Background(), m.Timeout)
	defer cancel()
	body := map[string]any{
		"type":      ev.Type,
		"timestamp": m.now().UTC().Format("2006-01-02T15:04:05.000Z"),
	}
	if ev.Type == RadioStarted {
		body["from"] = waveFrom
	}
	if ev.TrackID != "" {
		body["trackId"] = ev.TrackID
	}
	if ev.Type == TrackFinished || ev.Type == TrackSkipped {
		body["totalPlayedSeconds"] = ev.Played
	}
	q := url.Values{}
	if ev.Batch != "" {
		q.Set("batch-id", ev.Batch)
	}
	var res json.RawMessage
	return m.postJSON(ctx, "/rotor/station/"+waveStation+"/feedback", q, body, &res)
}

// Like добавляет трек в «Мне нравится» владельца токена.
func (m *MTS) Like(trackID string) error {
	ctx, cancel := context.WithTimeout(context.Background(), m.Timeout)
	defer cancel()
	uid, err := m.userID(ctx)
	if err != nil {
		return fmt.Errorf("uid: %w", err)
	}
	var res struct {
		Revision int `json:"revision"`
	}
	return m.post(ctx, "/users/"+url.PathEscape(uid)+"/likes/tracks/add-multiple",
		url.Values{"track-ids": {trackID}}, &res)
}

func (m *MTS) userID(ctx context.Context) (string, error) {
	m.uidMu.Lock()
	defer m.uidMu.Unlock()
	if m.uid != "" {
		return m.uid, nil
	}
	var st struct {
		Account struct {
			UID json.Number `json:"uid"`
		} `json:"account"`
	}
	if err := m.get(ctx, "/account/status", nil, &st); err != nil {
		return "", err
	}
	if st.Account.UID == "" {
		return "", fmt.Errorf("в /account/status нет uid")
	}
	m.uid = st.Account.UID.String()
	return m.uid, nil
}

// get делает GET к API и распаковывает поле result ответа в out.
func (m *MTS) get(ctx context.Context, path string, q url.Values, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		strings.TrimRight(m.BaseURL, "/")+path+"?"+q.Encode(), nil)
	if err != nil {
		return err
	}
	return m.do(req, out)
}

// post шлёт form в теле (как Android-клиент).
func (m *MTS) post(ctx context.Context, path string, form url.Values, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		strings.TrimRight(m.BaseURL, "/")+path, strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return m.do(req, out)
}

// postJSON шлёт body как JSON (rotor feedback).
func (m *MTS) postJSON(ctx context.Context, path string, q url.Values, body, out any) error {
	b, err := json.Marshal(body)
	if err != nil {
		return err
	}
	u := strings.TrimRight(m.BaseURL, "/") + path
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	return m.do(req, out)
}

func (m *MTS) do(req *http.Request, out any) error {
	req.Header.Set("Authorization", "OAuth "+m.Token)
	req.Header.Set("X-Yandex-Music-Client", mtsClientHeader)
	req.Header.Set("Accept-Language", "ru")
	req.Header.Set("User-Agent", m.UA)

	resp, err := m.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	var buf bytes.Buffer
	if _, err := buf.ReadFrom(resp.Body); err != nil {
		return err
	}
	if loc := resp.Header.Get("Location"); strings.Contains(loc, "captcha") {
		return fmt.Errorf("api вернул капчу (http %d)", resp.StatusCode)
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("http %d: %.200s", resp.StatusCode, buf.String())
	}
	var env struct {
		Result json.RawMessage `json:"result"`
	}
	if err := json.Unmarshal(buf.Bytes(), &env); err != nil {
		return fmt.Errorf("decode: %w", err)
	}
	body := env.Result
	if len(body) == 0 || string(body) == "null" {
		body = buf.Bytes() // get-file-info иногда отдаёт без обёртки result
	}
	return json.Unmarshal(body, out)
}
