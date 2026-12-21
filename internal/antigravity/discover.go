package antigravity

import (
	"context"
	"os"
	"slices"
)

// Model is a model agy offers the account, with its thinking levels.
type Model struct {
	ID            string
	Name          string
	Efforts       []string
	DefaultEffort string
}

// Account is what agy reports about who it runs as.
type Account struct {
	Plan    string
	Version string
	// Model is the model a new conversation starts on, agy's default.
	Model string
}

// Discover asks agy, in a folder of its own under dir, which models the signed-in account has and each one's thinking levels. Choosing a model runs nothing, so it costs no quota.
func Discover(ctx context.Context, dir string, cfg Config) ([]Model, Account, error) {
	folder, err := os.MkdirTemp(dir, "discover-")
	if err != nil {
		return nil, Account{}, err
	}
	defer os.RemoveAll(folder)
	cfg.Home = Home(folder)
	if err := cfg.Home.Prepare("", nil); err != nil {
		return nil, Account{}, err
	}
	p, err := Start(ctx, cfg)
	if err != nil {
		return nil, Account{}, err
	}
	defer p.Shutdown()
	session, err := p.New(ctx)
	if err != nil {
		return nil, Account{}, err
	}
	account := Account{Plan: session.Plan, Version: p.Agent, Model: session.Options.Model}
	models := make([]Model, 0, len(session.Options.Models))
	for _, choice := range session.Options.Models {
		options := session.Options
		if choice.Value != options.Model {
			if options, err = p.Set(ctx, session.ID, OptionModel, choice.Value); err != nil {
				return nil, account, err
			}
		}
		model := Model{ID: choice.Value, Name: choice.Name, DefaultEffort: options.Effort}
		for _, effort := range options.Efforts {
			model.Efforts = append(model.Efforts, effort.Value)
		}
		if !slices.Contains(model.Efforts, model.DefaultEffort) {
			model.DefaultEffort = ""
		}
		models = append(models, model)
	}
	return models, account, nil
}
