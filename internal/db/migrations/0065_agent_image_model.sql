-- An agent's image model (0096): an OpenRouter model whose output includes
-- images (openrouter/<author>/<slug>), used by the runner's generate_image
-- tool. It is the agent's, not a profile's: whichever profile is active,
-- the agent makes images with it. Empty: the agent has no image model, and
-- its runs are not offered generate_image.
ALTER TABLE agents ADD COLUMN image_model text NOT NULL DEFAULT '';
