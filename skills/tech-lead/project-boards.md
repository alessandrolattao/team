# Project boards

Read when `team project check`, run at your start and after a restart, prints a board.

An issue's card on the repository's project boards follows the issue's own status (Todo, In Progress, In Review, Done) only on a board whose Status field has that option. `team project check` prints each board linked to the repository that lacks one of them, with its number and what it lacks, and marks `(asked: yes|no)` the boards the user already answered about.

- **For each unmarked board, ask the user once** whether to add its missing statuses, naming the board and the statuses. Record the answer with `team project asked <project number> yes|no`, so you never ask again.
- **On a yes**, add each missing status: `team project add-status <project number> "<status>"`. It keeps every existing option and every card's value; from then on the cards move to it.
- **A board marked `(asked: no)` stays as it is**, unless the user asks for it later: then `add-status` as above.
- A board with no Status field is asked about like the others, and its answer recorded the same way. On a yes, tell the user that the Status field has to be made on GitHub: `add-status` cannot create it.
