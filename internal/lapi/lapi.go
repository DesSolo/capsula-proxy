// Package lapi включает локальный HTTP-API (lapi) внутри voice-agent, патча
// гейт-инструкцию в памяти работающего процесса -mode=app.
//
// Диспетчер lapi закрыт одной инструкцией `cbz w0, ...` по файловому смещению
// 0x13d770: пока байт-флаг равен нулю, все ручки отвечают "command not found".
// Замена cbz (40 25 00 34) на nop (1f 20 03 d5) открывает lapi целиком.
//
// Патч только в памяти: диск восстанавливается integrity-проверкой при старте,
// а любой ребут стирает патч. Поэтому прокси накладывает его на своём старте
// (и после каждого ребута, т.к. автозапускается через init.d). Запись идёт в
// /proc/<pid>/mem и требует root и совпадения uid (у нас прокси = root).
package lapi

import (
	"bufio"
	"bytes"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Options описывает, что и где патчить. Нули заполняются Defaults().
type Options struct {
	Process   string // подстрока в cmdline, напр. "voice-agent"
	ModeArg   string // обязательный аргумент процесса, напр. "-mode=app"
	OffsetHex string // файловое смещение гейта, напр. "13d770"
	ExpectHex string // ожидаемые байты (cbz), напр. "40250034"
	PatchHex  string // чем заменяем (nop), напр. "1f2003d5"
	WaitSec   int    // сколько секунд ждать появления процесса, по умолчанию 15
}

// Defaults подставляет значения для прошивки 44.90 (device_ver из разбора).
func (o *Options) Defaults() {
	if o.Process == "" {
		o.Process = "voice-agent"
	}
	if o.ModeArg == "" {
		o.ModeArg = "-mode=app"
	}
	if o.OffsetHex == "" {
		o.OffsetHex = "13d770"
	}
	if o.ExpectHex == "" {
		o.ExpectHex = "40250034" // cbz w0, +0x4a8
	}
	if o.PatchHex == "" {
		o.PatchHex = "1f2003d5" // nop
	}
	if o.WaitSec == 0 {
		o.WaitSec = 15
	}
}

// Enable находит процесс и накладывает патч. Идемпотентна: если гейт уже nop,
// возвращает nil без записи. При несовпадении ожидаемых байт НЕ пишет ничего
// (чужая прошивка / неверный адрес) и возвращает ошибку.
func Enable(o Options) error {
	o.Defaults()

	offset, err := strconv.ParseUint(strings.TrimPrefix(o.OffsetHex, "0x"), 16, 64)
	if err != nil {
		return fmt.Errorf("offset_hex %q: %w", o.OffsetHex, err)
	}
	expect, err := hex.DecodeString(o.ExpectHex)
	if err != nil || len(expect) == 0 {
		return fmt.Errorf("expect_hex %q: нужна hex-строка", o.ExpectHex)
	}
	patch, err := hex.DecodeString(o.PatchHex)
	if err != nil || len(patch) != len(expect) {
		return fmt.Errorf("patch_hex %q: нужна hex-строка длиной %d байт", o.PatchHex, len(expect))
	}

	pid, exe, err := waitProcess(o.Process, o.ModeArg, o.WaitSec)
	if err != nil {
		return err
	}

	addr, err := mapOffset(pid, exe, offset)
	if err != nil {
		return fmt.Errorf("pid %d: %w", pid, err)
	}

	mem, err := os.OpenFile(fmt.Sprintf("/proc/%d/mem", pid), os.O_RDWR, 0)
	if err != nil {
		return fmt.Errorf("open /proc/%d/mem (нужен root): %w", pid, err)
	}
	defer mem.Close()

	cur := make([]byte, len(expect))
	if _, err := mem.ReadAt(cur, int64(addr)); err != nil {
		return fmt.Errorf("read @%#x: %w", addr, err)
	}
	switch {
	case bytes.Equal(cur, patch):
		return nil // уже включено
	case !bytes.Equal(cur, expect):
		return fmt.Errorf("gate @%#x = %x, ожидали %x — другая прошивка/смещение, не трогаю", addr, cur, expect)
	}

	if _, err := mem.WriteAt(patch, int64(addr)); err != nil {
		return fmt.Errorf("write @%#x: %w", addr, err)
	}
	back := make([]byte, len(patch))
	if _, err := mem.ReadAt(back, int64(addr)); err != nil || !bytes.Equal(back, patch) {
		return fmt.Errorf("verify @%#x: прочитали %x", addr, back)
	}
	return nil
}

// waitProcess ждёт появления процесса до waitSec секунд (voice-agent может
// подниматься дольше прокси на холодном старте). Опрос раз в секунду.
func waitProcess(process, modeArg string, waitSec int) (int, string, error) {
	deadline := time.Now().Add(time.Duration(waitSec) * time.Second)
	for {
		pid, exe, err := findProcess(process, modeArg)
		if err == nil {
			return pid, exe, nil
		}
		if !time.Now().Before(deadline) {
			return 0, "", err
		}
		time.Sleep(time.Second)
	}
}

// findProcess ищет pid процесса, в cmdline которого есть и process, и modeArg.
// Возвращает также путь к exe (для сопоставления маппингов). Себя пропускает.
func findProcess(process, modeArg string) (int, string, error) {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return 0, "", err
	}
	self := os.Getpid()
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil || pid == self {
			continue
		}
		raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
		if err != nil {
			continue
		}
		cmd := string(bytes.ReplaceAll(raw, []byte{0}, []byte{' '}))
		if !strings.Contains(cmd, process) || !strings.Contains(cmd, modeArg) {
			continue
		}
		exe, _ := os.Readlink(fmt.Sprintf("/proc/%d/exe", pid))
		return pid, exe, nil
	}
	return 0, "", fmt.Errorf("процесс %q %q не найден", process, modeArg)
}

// mapOffset переводит файловое смещение в виртуальный адрес в процессе через
// /proc/<pid>/maps: берём исполняемый маппинг бинарника, чей диапазон файловых
// смещений накрывает offset. Работает и для PIE (ASLR), т.к. считаем от start.
func mapOffset(pid int, exe string, offset uint64) (uint64, error) {
	base := filepath.Base(exe)
	f, err := os.Open(fmt.Sprintf("/proc/%d/maps", pid))
	if err != nil {
		return 0, err
	}
	defer f.Close()

	sc := bufio.NewScanner(f)
	for sc.Scan() {
		// формат: start-end perms fileoff dev inode path
		fields := strings.Fields(sc.Text())
		if len(fields) < 6 {
			continue
		}
		perms, path := fields[1], fields[5]
		if !strings.Contains(perms, "x") {
			continue
		}
		if exe != "" && path != exe && filepath.Base(path) != base {
			continue
		}
		dash := strings.IndexByte(fields[0], '-')
		if dash < 0 {
			continue
		}
		start, err1 := strconv.ParseUint(fields[0][:dash], 16, 64)
		end, err2 := strconv.ParseUint(fields[0][dash+1:], 16, 64)
		fileoff, err3 := strconv.ParseUint(fields[2], 16, 64)
		if err1 != nil || err2 != nil || err3 != nil {
			continue
		}
		if offset >= fileoff && offset < fileoff+(end-start) {
			return start + (offset - fileoff), nil
		}
	}
	return 0, fmt.Errorf("исполняемый маппинг для смещения %#x не найден", offset)
}
