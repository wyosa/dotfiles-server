" Vim on servers, kept close to the desktop Neovim config — without plugins.
" Works with Vim 8.2 (Ubuntu 22.04) and newer.

" Vim's own defaults (syntax, filetype plugins, restore the cursor on
" reopen…) are skipped once a ~/.vimrc exists — load them first.
unlet! skip_defaults_vim
silent! source $VIMRUNTIME/defaults.vim

let mapleader = ' '
let maplocalleader = ' '

" ── Options ────────────────────────────────────────────────
set number relativenumber numberwidth=1
set mouse=a
set encoding=utf-8
set hidden
set confirm
set autoread

set breakindent
set undofile
" Undo history, swap and backup files live in ~/.vim, not next to the file.
for s:dir in ['undo', 'swap', 'backup']
   if !isdirectory(expand('~/.vim/' . s:dir))
      call mkdir(expand('~/.vim/' . s:dir), 'p', 0700)
   endif
endfor
set undodir=~/.vim/undo//
set directory=~/.vim/swap//
set backupdir=~/.vim/backup//

" Default indentation; filetype plugins may override it.
set tabstop=2 shiftwidth=2 softtabstop=2 expandtab
set autoindent smarttab

" Search ignores case unless the query has an uppercase letter.
set ignorecase smartcase
set hlsearch incsearch

set updatetime=250
set timeoutlen=300
set ttimeout ttimeoutlen=10

set splitright splitbelow
set cursorline
set scrolloff=10
set laststatus=2
set showcmd
set wildmenu wildmode=longest:full,full wildignorecase
silent! set wildoptions=pum
set backspace=indent,eol,start
set nojoinspaces
set belloff=all
set shortmess+=c

set listchars=tab:>\ ,trail:.,extends:>,precedes:<,nbsp:+
silent! set fillchars+=eob:\

" Open files with all folds expanded.
set foldlevel=99 foldlevelstart=99

" ripgrep for :grep (hidden files too, like the desktop search).
if executable('rg')
   set grepprg=rg\ --vimgrep\ --smart-case\ --hidden\ --glob\ '!.git'
   set grepformat=%f:%l:%c:%m
endif

" Status line: relative path, flags, filetype, encoding, position.
set statusline=\ %<%f\ %h%m%r%=%{&filetype}\ \ %{&fileencoding!=#''?&fileencoding:&encoding}\ \ %l:%c\ \ %P\

" ── Colors ─────────────────────────────────────────────────
" Terminal palette with a transparent background, like onedark (light,
" transparent) on the desktop. DFS_THEME=dark (~/.bashrc.local) for dark.
let &background = $DFS_THEME ==# 'dark' ? 'dark' : 'light'
syntax enable
function! s:Colors() abort
   highlight CursorLine cterm=NONE
   highlight CursorLineNr cterm=bold
   highlight Comment cterm=NONE
   if &background ==# 'light'
      highlight CursorLine ctermbg=254
      highlight LineNr ctermfg=248
      highlight StatusLine cterm=NONE ctermbg=252 ctermfg=236
      highlight StatusLineNC cterm=NONE ctermbg=254 ctermfg=244
      highlight VertSplit cterm=NONE ctermbg=NONE ctermfg=250
   else
      highlight CursorLine ctermbg=236
      highlight LineNr ctermfg=240
      highlight StatusLine cterm=NONE ctermbg=238 ctermfg=252
      highlight StatusLineNC cterm=NONE ctermbg=236 ctermfg=244
      highlight VertSplit cterm=NONE ctermbg=NONE ctermfg=238
   endif
endfunction
augroup dfs_colors
   autocmd!
   autocmd ColorScheme * call s:Colors()
augroup END
call s:Colors()

" ── Keymaps ────────────────────────────────────────────────
" Clear search highlight: Esc twice. Unlike Neovim, Vim reads Alt keys and
" terminal replies as Esc sequences, which a single-Esc mapping breaks.
nnoremap <silent> <Esc><Esc> :nohlsearch<CR>

" Leave terminal mode.
if exists(':terminal')
   tnoremap <C-q> <C-\><C-n>
endif

" Move between split windows.
nnoremap <C-h> <C-w><C-h>
nnoremap <C-l> <C-w><C-l>
nnoremap <C-j> <C-w><C-j>
nnoremap <C-k> <C-w><C-k>

" Alt-h/j/k/l move the shared border between adjacent windows.
function! s:ResizeSplit(dir) abort
   let l:vertical = a:dir ==# 'h' || a:dir ==# 'l'
   let l:negative = l:vertical ? 'h' : 'k'
   let l:positive = l:vertical ? 'l' : 'j'
   let l:current = win_getid()
   let l:negative_win = win_getid(winnr(l:negative))
   let l:positive_win = win_getid(winnr(l:positive))
   let l:target = 0
   if a:dir ==# l:negative
      " Grow/shrink the window on the left (or above) this border.
      if l:negative_win != l:current
         let l:target = l:negative_win
      elseif l:positive_win != l:current
         let l:target = l:current
      endif
   else
      if l:positive_win != l:current
         let l:target = l:current
      elseif l:negative_win != l:current
         let l:target = l:negative_win
      endif
   endif
   if !l:target
      return
   endif
   let l:command = (l:vertical ? 'vertical resize ' : 'resize ') . (a:dir ==# l:negative ? '-3' : '+3')
   call win_execute(l:target, l:command)
endfunction
" The terminal sends Alt-x as Esc x.
for s:key in ['h', 'j', 'k', 'l']
   execute 'set <M-' . s:key . ">=\e" . s:key
   execute 'nnoremap <silent> <M-' . s:key . '> :call <SID>ResizeSplit(''' . s:key . ''')<CR>'
endfor

" <leader>t toggles text display options.
nnoremap <leader>ts :setlocal spell!<CR>
nnoremap <leader>tw :setlocal wrap!<CR>
nnoremap <leader>tl :setlocal list!<CR>

" <leader>s searches, like Telescope on the desktop.
nnoremap <leader>sf :find **/*
nnoremap <leader>sg :silent grep!<Space>
nnoremap <silent> <leader>sw :silent grep! -w <C-r><C-w><CR>:copen<CR>
nnoremap <leader>s. :browse oldfiles<CR>
nnoremap <leader>sh :help<Space>
nnoremap <leader><leader> :ls<CR>:buffer<Space>
" fzf, when its Vim plugin is installed (Debian/Ubuntu fzf package).
for s:fzf in ['/usr/share/doc/fzf/examples', '/usr/share/vim/vimfiles']
   if filereadable(s:fzf . '/plugin/fzf.vim')
      execute 'set runtimepath+=' . s:fzf
      nnoremap <silent> <leader>sf :FZF<CR>
      break
   endif
endfor
" Results of :grep open in the quickfix list.
augroup dfs_quickfix
   autocmd!
   autocmd QuickFixCmdPost [^l]* cwindow
augroup END
set path=.,**
set wildignore+=*/.git/*,*/node_modules/*,*/.venv/*,*/__pycache__/*

" \ toggles the file tree (netrw), like Neo-tree.
let g:netrw_banner = 0
let g:netrw_liststyle = 3
let g:netrw_winsize = 25
let g:netrw_browse_split = 4
let g:netrw_altv = 1
nnoremap <silent> \ :Lexplore<CR>

" ── Autocommands ───────────────────────────────────────────
augroup dfs_vimrc
   autocmd!
   " server.env, hosts/*.env hold tokens: no undo file that outlives deleting
   " them (nor backup or swap copies).
   autocmd BufReadPre,BufNewFile *.env setlocal noundofile nobackup nowritebackup noswapfile
   " Briefly highlight yanked text.
   if exists('##TextYankPost')
      autocmd TextYankPost * call s:YankHighlight()
      " Yanks also go to the local clipboard through the terminal (OSC 52):
      " works over SSH and inside tmux (set-clipboard on).
      autocmd TextYankPost * call s:YankOSC52()
   endif
   " Reload files changed on disk.
   autocmd FocusGained,BufEnter,CursorHold * if mode() !=# 'c' && getcmdwintype() ==# '' | silent! checktime | endif
   " Large files (over 1 MiB): no syntax, no undo file.
   autocmd BufReadPre * if getfsize(expand('<afile>')) > 1048576 | setlocal syntax=off noundofile | endif
   " Compose and workflow files are YAML.
   autocmd BufNewFile,BufRead compose*.y*ml,docker-compose*.y*ml setfiletype yaml
augroup END

function! s:YankHighlight() abort
   if v:event.operator !=# 'y' || !exists('*matchadd')
      return
   endif
   let l:win = win_getid()
   let l:id = matchadd('IncSearch', '\%''\[\_.*\%'']\_.')
   call timer_start(150, {-> s:YankHighlightClear(l:id, l:win)})
endfunction

function! s:YankHighlightClear(id, win) abort
   silent! call matchdelete(a:id, a:win)
endfunction

function! s:YankOSC52() abort
   if v:event.operator !=# 'y' || (v:event.regname !=# '' && v:event.regname !=# '+') || !exists('*echoraw')
      return
   endif
   let l:text = join(v:event.regcontents, "\n")
   if v:event.regtype ==# 'V'
      let l:text .= "\n"
   endif
   " 100 KB is plenty for a clipboard and below terminal limits.
   if strlen(l:text) > 100000
      return
   endif
   call echoraw("\e]52;c;" . s:Base64(l:text) . "\x07")
endfunction

function! s:Base64(text) abort
   let l:chars = 'ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/'
   let l:bytes = map(range(strlen(a:text)), 'char2nr(a:text[v:val])')
   let l:out = []
   for l:i in range(0, len(l:bytes) - 1, 3)
      let l:chunk = l:bytes[l:i : l:i + 2]
      let l:n = l:chunk[0] * 65536 + get(l:chunk, 1, 0) * 256 + get(l:chunk, 2, 0)
      call add(l:out, l:chars[l:n / 262144] . l:chars[(l:n / 4096) % 64]
            \ . (len(l:chunk) > 1 ? l:chars[(l:n / 64) % 64] : '=')
            \ . (len(l:chunk) > 2 ? l:chars[l:n % 64] : '='))
   endfor
   return join(l:out, '')
endfunction

" Per-server additions.
if filereadable(expand('~/.vimrc.local'))
   source ~/.vimrc.local
endif
