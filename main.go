package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"golang.org/x/term"
)

var version = "dev"

const usage = `srvmon - monitor de servidores (Linux y Windows)

Uso: srvmon <comando> [opciones]

Consultar
  tui        Panel interactivo a pantalla completa en la consola
  status     Resumen de métricas          --json  --watch
  access     Accesos remotos (SSH, RDP)   -f  -n 30  --failed  --user X  --ip X  --json
  logs       Logs importantes             -f  -n 30  --errors  --json
  alerts     Historial de alertas         -f  -n 30  --json

Servidor
  serve      Inicia el recolector y la interfaz web en primer plano
  init       Crea la configuración y genera la contraseña web  --listen IP:PUERTO
  passwd     Cambia la contraseña web
  install    Instala y arranca el servicio del sistema         --listen IP:PUERTO
             --phone activa el panel en un teléfono Android por USB
  phone      Comprueba la conexión con el teléfono
  server     Otros servidores que mostrar en el teléfono: list | add URL | remove NOMBRE
  uninstall  Elimina el servicio (conserva configuración e historial)
  version    Muestra la versión

Opciones comunes
  --url URL      Consulta un srvmon remoto (contraseña en SRVMON_PASSWORD o por teclado)
  --config RUTA  Archivo de configuración
`

type options struct {
	config, url, listen, user, ip, name string
	n                                   int
	follow, json, failed                bool
	errors, watch, phone                bool
}

func main() {
	cmd := "help"
	args := os.Args[1:]
	if len(args) > 0 {
		cmd, args = args[0], args[1:]
	}
	var o options
	fl := flag.NewFlagSet(cmd, flag.ExitOnError)
	fl.Usage = func() { fmt.Fprint(os.Stderr, usage) }
	fl.StringVar(&o.config, "config", "", "")
	switch cmd {
	case "tui", "status", "access", "logs", "alerts":
		fl.StringVar(&o.url, "url", "", "")
	}
	switch cmd {
	case "access", "logs", "alerts":
		fl.BoolVar(&o.follow, "f", false, "")
		fl.IntVar(&o.n, "n", 30, "")
	}
	switch cmd {
	case "status", "access", "logs", "alerts":
		fl.BoolVar(&o.json, "json", false, "")
	}
	switch cmd {
	case "status":
		fl.BoolVar(&o.watch, "watch", false, "")
	case "access":
		fl.BoolVar(&o.failed, "failed", false, "")
		fl.StringVar(&o.user, "user", "", "")
		fl.StringVar(&o.ip, "ip", "", "")
	case "logs":
		fl.BoolVar(&o.errors, "errors", false, "")
	case "init", "install":
		fl.StringVar(&o.listen, "listen", "", "")
	}
	if cmd == "install" {
		fl.BoolVar(&o.phone, "phone", false, "")
	}
	var action, target string
	if cmd == "server" { // las opciones pueden ir después de los argumentos
		fl.StringVar(&o.name, "name", "", "")
		for _, p := range []*string{&action, &target} {
			if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
				*p, args = args[0], args[1:]
			}
		}
	}
	fl.Parse(args)
	if fl.NArg() > 0 {
		fatal(fmt.Errorf("argumento no reconocido: %s", fl.Arg(0)))
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	var err error
	switch cmd {
	case "server", "phone", "passwd":
		if systemConfigHidden(o.config) {
			fatal(errors.New("la configuración del servicio requiere permisos de administrador: repite el comando con sudo"))
		}
	}
	switch cmd {
	case "help", "-h", "--help":
		fmt.Print(usage)
	case "version", "--version":
		fmt.Println("srvmon", version, runtime.GOOS+"/"+runtime.GOARCH)
	case "serve":
		path := findConfig(o.config)
		run := func(ctx context.Context) error {
			cfg, _, err := loadConfig(path)
			if err != nil {
				return err
			}
			return serve(ctx, cfg, filepath.Join(stateDir(path), "alerts.jsonl"))
		}
		var isService bool
		if isService, err = runAsService(run); !isService && err == nil {
			err = run(ctx)
		}
	case "init":
		err = cmdInit(findConfig(o.config), o.listen)
	case "passwd":
		err = cmdPasswd(findConfig(o.config))
	case "install":
		if !isAdmin() {
			err = errors.New("se necesitan permisos de administrador (sudo, o PowerShell como Administrador)")
		} else if err = cmdInit(systemConfigPath(), o.listen); err == nil {
			if o.phone {
				if err = enablePhone(); err != nil {
					break
				}
			}
			if err = installService(); err == nil {
				err = waitService()
			}
			if err == nil {
				fmt.Println("Servicio instalado y en marcha.")
			}
		}
	case "server":
		err = cmdServer(findConfig(o.config), action, target, o.name)
	case "phone":
		var cfg Config
		if cfg, _, err = loadConfig(findConfig(o.config)); err == nil {
			err = cmdPhone(ctx, cfg.Phone)
		}
	case "uninstall":
		if !isAdmin() {
			err = errors.New("se necesitan permisos de administrador")
		} else if err = uninstallService(); err == nil {
			fmt.Println("Servicio eliminado. La configuración sigue en", systemDir())
		}
	case "tui", "status", "access", "logs", "alerts":
		err = query(ctx, cmd, o)
	default:
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	if err != nil {
		fatal(err)
	}
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, "srvmon:", err)
	os.Exit(1)
}

func cmdInit(path, listen string) error {
	pw, err := ensureConfig(path, listen)
	if err != nil {
		return err
	}
	c, _, err := loadConfig(path)
	if err != nil {
		return err
	}
	fmt.Println("Configuración:", path)
	fmt.Println("Dirección web:", c.Listen)
	if pw != "" {
		fmt.Println("Contraseña web:", pw, " (guárdala: no se volverá a mostrar)")
	}
	return nil
}

// enablePhone prepara el acceso USB y activa el panel en la configuración.
func enablePhone() error {
	path := systemConfigPath()
	c, _, err := loadConfig(path)
	if err != nil {
		return err
	}
	if err := setupPhone(c.Phone); err != nil {
		return err
	}
	c.Phone.Enabled = true
	if err := saveConfig(path, c); err != nil {
		return err
	}
	fmt.Println("Panel del teléfono activado: conecta el teléfono con la depuración USB encendida.")
	return nil
}

func readSecret(prompt string) (string, error) {
	fd := int(os.Stdin.Fd())
	if !term.IsTerminal(fd) {
		b, err := io.ReadAll(io.LimitReader(os.Stdin, 4096))
		return strings.TrimRight(string(b), "\r\n"), err
	}
	fmt.Fprint(os.Stderr, prompt)
	b, err := term.ReadPassword(fd)
	fmt.Fprintln(os.Stderr)
	return string(b), err
}

func cmdPasswd(path string) error {
	c, _, err := loadConfig(path)
	if err != nil {
		return err
	}
	pw, err := readSecret("Nueva contraseña (mínimo 10 caracteres): ")
	if err != nil {
		return err
	}
	if len([]rune(pw)) < 10 {
		return errors.New("la contraseña debe tener al menos 10 caracteres")
	}
	if term.IsTerminal(int(os.Stdin.Fd())) {
		again, err := readSecret("Repítela: ")
		if err != nil {
			return err
		}
		if again != pw {
			return errors.New("las contraseñas no coinciden")
		}
	}
	if c.PasswordHash, err = hashPassword(pw); err != nil {
		return err
	}
	if err := saveConfig(path, c); err != nil {
		return err
	}
	fmt.Println("Contraseña guardada en", path+". Reinicia el servicio para aplicarla:", restartHint())
	return nil
}

// waitService comprueba que el servicio sigue vivo tras arrancar: un error de
// configuración o un puerto ocupado lo tumban en el primer segundo.
func waitService() error {
	for range 4 {
		time.Sleep(time.Second)
		if st := serviceStatus("srvmon"); !st.Up {
			return fmt.Errorf("el servicio se instaló pero no arranca (%s). Mira el motivo con: %s", st.State, serviceLogHint())
		}
	}
	return nil
}

func copySelf(dst string) error {
	src, err := os.Executable()
	if err != nil {
		return err
	}
	if src, err = filepath.EvalSymlinks(src); err != nil {
		return err
	}
	if a, err := os.Stat(src); err == nil {
		if b, err := os.Stat(dst); err == nil && os.SameFile(a, b) {
			return nil
		}
	}
	b, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	tmp := dst + ".new" // renombrar permite reemplazar un binario en uso en Linux
	if err := os.WriteFile(tmp, b, 0o755); err != nil {
		return err
	}
	return os.Rename(tmp, dst)
}
