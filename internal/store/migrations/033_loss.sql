CREATE TABLE losses (
 loss_id INTEGER PRIMARY KEY,
 device_id TEXT NOT NULL REFERENCES devices(device_id),
 generation INTEGER NOT NULL CHECK(generation>0),
 reason TEXT NOT NULL CHECK(reason IN ('lost','sleep','voluntary')),
 detected_at INTEGER NOT NULL,
 grace_s INTEGER NOT NULL CHECK(grace_s>=0),
 due_at INTEGER NOT NULL CHECK(due_at>=detected_at),
 state TEXT NOT NULL CHECK(state IN ('suspect','recovered','due')),
 UNIQUE(device_id,generation)
) STRICT;

CREATE TABLE continuations (
 loss_id INTEGER NOT NULL REFERENCES losses(loss_id),
 role_ref TEXT NOT NULL,
 prior_epoch INTEGER NOT NULL CHECK(prior_epoch>0),
 state TEXT NOT NULL CHECK(state IN ('pending','cancelled','held','waiting_capacity','assigned')),
 next_epoch INTEGER,
 decision_ref TEXT NOT NULL UNIQUE,
 PRIMARY KEY(loss_id,role_ref,prior_epoch)
) STRICT;
