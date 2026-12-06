/**
 * Mirrors backend safety.IsDestructiveCommand heuristics in the Web UI so
 * approval cards do not mislead users with Folder/Prefix or Session buttons
 * for commands that the backend forces to exact one-shot approval.
 */
export function isDestructiveCommandText(command?: string): boolean {
  const raw = (command ?? '').trim();
  if (!raw) return false;

  const segs = raw.split(/\n|;|&&|\|\||\||&/).map((s) => s.trim()).filter(Boolean);
  for (const seg of segs) {
    const tokens = seg
      .split(/\s+/)
      .map((t) => t.replace(/^['"]|['"]$/g, ''))
      .filter(Boolean);
    if (tokens.length === 0) continue;

    // Strip leading env assignments (FOO=bar) and wrappers (sudo, env, command, nohup, time)
    let i = 0;
    while (i < tokens.length) {
      const base = tokens[i].split('/').pop() ?? tokens[i];
      if (/^[A-Za-z_][A-Za-z0-9_]*=/.test(tokens[i])) {
        i++;
        continue;
      }
      if (base === 'sudo' || base === 'env' || base === 'command' || base === 'nohup' || base === 'time') {
        i++;
        while (i < tokens.length && tokens[i].startsWith('-')) i++;
        continue;
      }
      break;
    }
    if (i >= tokens.length) continue;

    const bin = (tokens[i].split('/').pop() ?? tokens[i]).toLowerCase();
    const args = tokens.slice(i + 1);

    if (bin === 'rm' || bin === 'rmdir' || bin === 'unlink' || bin === 'shred' || bin === 'truncate') {
      return true;
    }
    if ((bin === 'sh' || bin === 'bash' || bin === 'zsh' || bin === 'dash') && args.includes('-c')) {
      const idx = args.indexOf('-c');
      if (idx >= 0 && idx + 1 < args.length && isDestructiveCommandText(args.slice(idx + 1).join(' '))) {
        return true;
      }
    }
    if (bin === 'find' || bin === 'fd' || bin === 'fdfind') {
      if (args.some((a) => a.toLowerCase() === '-delete')) return true;
      if (args.some((a) => /\b(rm|rmdir|unlink|shred|truncate)\b/i.test(a))) return true;
    }
    if (bin === 'xargs' && args.some((a) => /^(rm|rmdir|unlink|shred|truncate)$/i.test(a.split('/').pop() ?? a))) {
      return true;
    }
    if (bin === 'git') {
      let gi = 0;
      while (gi < args.length && args[gi].startsWith('-')) {
        const f = args[gi];
        gi++;
        if ((f === '-C' || f === '-c' || f === '--git-dir' || f === '--work-tree') && gi < args.length) {
          gi++;
        }
      }
      if (gi < args.length) {
        const sub = args[gi];
        const sArgs = args.slice(gi + 1);
        const hasLong = (...names: string[]) => sArgs.some((a) => names.includes(a));
        const hasShort = (ch: string) =>
          sArgs.some((a) => a.startsWith('-') && !a.startsWith('--') && a.slice(1).includes(ch));

        if (sub === 'reset' && hasLong('--hard', '--merge', '--keep')) return true;
        if (sub === 'checkout' && (hasLong('--', '.', '--force') || hasShort('f'))) return true;
        if (sub === 'switch' && (hasLong('--force', '--discard-changes') || hasShort('f'))) return true;
        if (sub === 'restore' && (!(hasLong('--staged') || hasShort('S')) || hasLong('--worktree') || hasShort('W'))) {
          return true;
        }
        if (sub === 'clean' && !hasLong('--dry-run') && !hasShort('n')) return true;
        if (sub === 'stash' && sArgs.some((a) => a === 'drop' || a === 'clear')) return true;
        if (sub === 'branch' && (hasShort('D') || ((hasLong('--delete') || hasShort('d')) && (hasLong('--force') || hasShort('f'))))) {
          return true;
        }
        if (sub === 'push' && (hasLong('--force', '--force-with-lease', '--force-if-includes', '--delete') || hasShort('f') || hasShort('d'))) {
          return true;
        }
      }
    }
  }
  return false;
}
