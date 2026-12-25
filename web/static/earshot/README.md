These modules come from [Earshot](https://github.com/brennanMKE/Earshot), v0.2.0, commit
`0fd043cd7771542d575b7970955bf80e89f55d4b` (`internal/earshot/ui`). They find out in the browser when
a person has stopped talking. Don't change them here: change them there and copy them again with
`scripts/update-earshot.sh`. Their own tests are in Earshot too. `../js/listen.mjs` is how Agora uses them.
