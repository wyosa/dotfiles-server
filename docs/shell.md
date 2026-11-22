# Shell

bash, readline, tmux, vim and git — linked from the repo into `~`, so a
`git pull` updates them.

```bash
bash scripts/dotfiles.sh
```

Existing files are moved to `*.backup.<date>`. Git identity goes to
`~/.gitconfig.local`, not the repo.

## Suggestions as you type

[ble.sh](https://github.com/akinomyoga/ble.sh) shows the rest of a matching
command from history in gray, like fish, and highlights the syntax.

| | |
|---|---|
| `→`, `End` | accept the suggestion |
| `Alt-F` | accept one word |
| `↑` / `↓` | history entries starting with what is typed |

A pinned build, checked by sha256, in `~/.local/share/blesh`.
`DFS_BLESH=0 bash` starts a shell without it, `BLESH=0` in `server.env`
removes it.

## Keys and tools

| | |
|---|---|
| `Ctrl-R` | fuzzy history (fzf) |
| `Ctrl-T` | fuzzy file picker, inserts the path |
| `Alt-C` | fuzzy cd |
| `Tab` | completion, case-insensitive, all matches at once |

Installed by the `packages` step: fzf, ripgrep (`rg`), fd (`fd`), bat (`bat`),
btop, duf, ncdu, htop, jq, tree.

## History

Shared across sessions and written after every command. Commands with
secrets (`TOKEN=`, `PASSWORD=`, `SECRET…=`, `AUTHKEY=`, `…_KEY=`) and any
command typed with a leading space are not saved.

Without the `docker` group ([docker.md](docker.md#docker-group)) `docker`,
`dc`, `dps`, `dimg` and `dlog` run through `sudo`.

## Prompt

```
user@host:~/app (main) ✗ 1 · 12s$
```

Red user@host for root. The exit code shows when it is not 0, the duration
when a command ran 5 s or longer (`DFS_PROMPT_SLOW`). History is written
after every command and shared between sessions.

## Aliases

| | |
|---|---|
| `ll` `la` `lt` | listings |
| `dc` `dps` `dlog` | docker compose, containers, logs |
| `sctl` `jctl` | systemctl, journalctl with sudo |
| `apti` `aptr` `apts` | apt install, remove, search |
| `update` `cleanup` | apt upgrade, autoremove |
| `ports` `myip` `myipext` | listening ports, addresses |
| `mkcd` `fh` | mkdir + cd, find by name |

`aliases` lists them all.

## tmux

Prefix `Ctrl-A`. `|` and `-` split, `h/j/k/l` move between panes, `S`
types into all panes, `r` reloads the config. Mouse on, vi copy mode;
copying reaches your local clipboard over SSH (OSC 52). The status bar
shows the host and the load.

`TMUX_AUTO=1` (asked by the step): every SSH login joins the session
`main`, detaching logs out.

## vim

Close to a desktop Neovim setup, no plugins.

| | |
|---|---|
| `Space` | leader |
| `Ctrl-h/j/k/l` | move between splits |
| `Alt-h/j/k/l` | move the split border |
| `<leader>sf` | find a file (fzf when available) |
| `<leader>sg` · `<leader>sw` | grep (ripgrep) · the word under the cursor |
| `<leader>s.` · `<leader><leader>` | recent files · buffers |
| `<leader>ts` `tw` `tl` | toggle spelling, wrap, invisible characters |
| `\` | file tree (netrw) |
| `Esc Esc` | clear the search highlight |

Relative numbers, 2-space indent, smartcase search, persistent undo in
`~/.vim`. Yanks are highlighted and copied to your local clipboard over SSH.
Files over 1 MiB open without syntax highlighting.

## Per server

Not in the repo, loaded last:

| | |
|---|---|
| `~/.bashrc.local` | `DFS_THEME=dark` for a dark terminal (default light: fzf, bat, vim, suggestions), `PROMPT_COLOR='01;35'` to mark production |
| `~/.vimrc.local` | vim additions |
| `~/.gitconfig.local` | `user.name`, `user.email` |
