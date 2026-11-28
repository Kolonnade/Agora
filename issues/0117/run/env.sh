# Shared settings for the #0117 experiment scripts. Source it; don't run it.
# EXP holds everything the experiment writes: binaries, agora.env, state.json,
# logs, the runner's data and workspace. WT is an Agora worktree.
: "${EXP:=$HOME/.local/share/agora-exp0117}"
: "${WT:?set WT to an Agora worktree}"
: "${MLX_MODELS:=$HOME/.local/share/mlx-models}"
export EXP WT MLX_MODELS
mkdir -p "$EXP"
