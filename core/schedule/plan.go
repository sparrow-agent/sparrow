// Package schedule owns desktop jobs independently of the CLI and session tools.
// Its synchronous methods can touch disk and must run off the UI thread.
package schedule

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	sdk "github.com/sparrow-agent/sparrow-agent/schedule"
	"github.com/sparrow-agent/sparrow/core/workspace"
)

type Frequency string

const (
	Hourly Frequency = "hourly"
	Daily  Frequency = "daily"
	Custom Frequency = "custom"
)

type Plan struct {
	Frequency      Frequency
	Hour, Minute   int
	Cron, TimeZone string
}

func (p Plan) job() (sdk.Job, error) {
	var j sdk.Job
	switch p.Frequency {
	case Hourly:
		j.Kind, j.IntervalSeconds = sdk.KindInterval, 3600
		return j, nil
	case Daily:
		p.Cron = fmt.Sprintf("%d %d * * *", p.Minute, p.Hour)
	case Custom:
	default:
		return j, errors.New("请选择执行周期")
	}
	if strings.TrimSpace(p.TimeZone) == "" {
		return j, errors.New("请选择 IANA 时区或 UTC")
	}
	expr, err := sdk.ParseCron(p.Cron, p.TimeZone)
	if err != nil {
		return j, err
	}
	j.Kind, j.Cron, j.TimeZone = sdk.KindCron, expr.String(), expr.TimeZone()
	return j, nil
}

// Preview returns local wall times for calendar jobs. Hourly jobs are elapsed
// intervals and use the caller's display location.
func (p Plan) Preview(after time.Time) ([3]time.Time, error) {
	var times [3]time.Time
	j, err := p.job()
	if err != nil {
		return times, err
	}
	loc := after.Location()
	if j.Kind == sdk.KindCron {
		loc, err = time.LoadLocation(j.TimeZone)
		if err != nil {
			return times, err
		}
	}
	for i := range times {
		after, err = j.NextFire(after)
		if err != nil {
			return [3]time.Time{}, err
		}
		times[i] = after.In(loc)
	}
	return times, nil
}

// Directory binds the canonical path to the identity observed at confirmation.
type Directory struct{ Path, Identity string }

func ConfirmDirectory(path string) (Directory, error) {
	root, err := workspace.Open(path)
	if err != nil {
		return Directory{}, err
	}
	defer root.Close()
	return confirmed(root)
}

func confirmed(root *workspace.Root) (Directory, error) {
	id := root.Identity()
	st, ok := id.Info().Sys().(*syscall.Stat_t)
	if !ok || !validText(id.Path) {
		return Directory{}, workspace.ErrPath
	}
	return Directory{id.Path, fmt.Sprintf("%d:%d", st.Dev, st.Ino)}, nil
}

func (d Directory) Validate() error {
	actual, err := ConfirmDirectory(d.Path)
	if err != nil {
		return err
	}
	if actual != d {
		return workspace.ErrRootChanged
	}
	return nil
}

type Config struct {
	Name, Prompt, Provider, Model string
	Directory                     Directory
	Plan                          Plan
	Enabled                       bool
}

func validText(v string) bool {
	return v != "" && strings.TrimSpace(v) == v && utf8.ValidString(v) && !strings.ContainsRune(v, 0)
}

func (c Config) input() (sdk.CreateJobInput, error) {
	var in sdk.CreateJobInput
	if !validText(c.Name) || !validText(c.Provider) || !validText(c.Model) || !validText(strings.TrimSpace(c.Prompt)) ||
		!filepath.IsAbs(c.Directory.Path) || !validText(c.Directory.Path) || !validText(c.Directory.Identity) {
		return in, errors.New("请核对任务名称、目录、提供商、模型和提示词")
	}
	j, err := c.Plan.job()
	if err != nil {
		return in, err
	}
	return sdk.CreateJobInput{Name: c.Name, Prompt: c.Prompt, WorkingDir: c.Directory.Path, Model: c.Model,
		Metadata: map[string]string{"provider": c.Provider, "directory": c.Directory.Identity, "frequency": string(c.Plan.Frequency)},
		Kind:     j.Kind, IntervalSeconds: j.IntervalSeconds, Cron: j.Cron, TimeZone: j.TimeZone, Enabled: &c.Enabled}, nil
}

func config(j sdk.Job) Config {
	p := Plan{Frequency: Frequency(j.Metadata["frequency"]), TimeZone: j.TimeZone}
	switch p.Frequency {
	case Daily:
		fmt.Sscanf(j.Cron, "%d %d", &p.Minute, &p.Hour)
	case Custom:
		p.Cron = j.Cron
	}
	return Config{j.Name, j.Prompt, j.Metadata["provider"], j.Model, Directory{j.WorkingDir, j.Metadata["directory"]}, p, j.Enabled}
}
