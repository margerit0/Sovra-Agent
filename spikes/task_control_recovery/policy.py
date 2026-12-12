"""Synthetic Gate and evaluation queue; policy facts are fixtures, not a provider ACL."""

from journal import key


OPEN = {'evaluating', 'queued'}


def eligible(rules, mandate, members):
    if not rules['listening']:
        return False
    basis = mandate['basis']
    if basis == 'follow':
        return True
    if basis not in {'explicit', 'allowlist', 'rule'}:
        return False
    if basis in {'explicit', 'rule'} and not (
            rules['qualified'] and mandate['requester'] in members
            and rules['strength'] >= mandate['strength']):
        return False
    if basis in {'allowlist', 'rule'} and not rules['allowlisted']:
        return False
    return basis != 'rule' or (rules['auto'] and rules['rule'])


def enqueue(book, event, thread, target, *, intent='accept', actor='owner', basis='explicit'):
    busy = False
    for ref, row in book.evaluations.items():
        if row['thread'] != thread or row['status'] == 'unavailable':
            continue
        if row['event'] == event and row['intent'] == intent:
            if (row['target'], row['intent'], row['actor'], row['basis']) != (target, intent, actor, basis):
                book.conflicts.append(dict(ref=ref, reason='different_evaluation'))
                return None
            return ref
        busy |= row['status'] == 'evaluating'
    ref = key(thread, event, intent, book.policy)
    book.evaluations[ref] = dict(event=event, thread=thread, target=target, intent=intent, actor=actor,
                                 basis=basis, policy=book.policy, status='queued' if busy else 'evaluating')
    return ref


def advance(book, thread):
    for row in book.evaluations.values():
        if row['thread'] == thread and row['status'] == 'queued':
            row['status'] = 'evaluating'
            return


def replace(book, changes):
    if not changes.keys() <= book.rules.keys():
        raise ValueError('unknown fixture rule')
    if all(book.rules[k] == v for k, v in changes.items()):
        return False
    book.rules.update(changes)
    book.policy += 1
    pending = [row for row in book.evaluations.values() if row['status'] in OPEN]
    for row in pending:
        row['status'] = 'unavailable'
    for row in pending:
        enqueue(book, row['event'], row['thread'], row['target'], intent=row['intent'],
                actor=row['actor'], basis=row['basis'])
    return True
