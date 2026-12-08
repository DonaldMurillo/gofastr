package framework

type App struct{}

func Main(app *App, addr string) {}

func MainFunc(build func() (*App, string, error)) {}

func NewApp() *App { return &App{} }
