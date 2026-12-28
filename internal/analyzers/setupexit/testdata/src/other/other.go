package other

type App struct{}

func Main(*App, string) {}

func MainFunc(func() (*App, string, error)) {}
