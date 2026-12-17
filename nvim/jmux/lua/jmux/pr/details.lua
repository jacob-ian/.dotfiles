-- <details> blocks in a comment body, parsed into a tree so the view can fold
-- them the way GitHub does.

local M = {}

local function summary_text(raw)
  local text = vim.trim((raw:gsub("<[^>]+>", "")))
  return text ~= "" and text or "Details"
end

-- parse turns body lines into nodes: { text, src } for a line, or
-- { summary, open, src, children } for a <details> block. src is the index of
-- the line the node came from.
function M.parse(lines)
  local root = { children = {} }
  local stack = { root }
  local fence
  -- summary is the node still collecting a <summary> that spans lines.
  local summary

  local function push_line(text, src)
    local kids = stack[#stack].children
    kids[#kids + 1] = { text = text, src = src }
  end

  local function consume(text, src)
    if summary then
      local head, rest = text:match "^(.-)</[sS][uU][mM][mM][aA][rR][yY]>(.*)$"
      summary.raw = summary.raw .. " " .. (head or text)
      if not head then
        return
      end
      summary.summary = summary_text(summary.raw)
      summary.raw, summary = nil, nil
      text = rest
      if vim.trim(text) == "" then
        return
      end
    end

    local mark = text:match "^%s*(```+)" or text:match "^%s*(~~~+)"
    if mark then
      if not fence then
        fence = mark:sub(1, 1)
      elseif fence == mark:sub(1, 1) then
        fence = nil
      end
      return push_line(text, src)
    end
    if fence then
      return push_line(text, src)
    end

    local attrs, rest = text:match "^%s*<[dD][eE][tT][aA][iI][lL][sS]([^>]*)>(.*)$"
    if attrs then
      local node =
        { summary = "Details", open = attrs:lower():find "%f[%a]open%f[%A]" ~= nil, src = src, children = {} }
      local kids = stack[#stack].children
      kids[#kids + 1] = node
      stack[#stack + 1] = node
      node.pending = true
      if vim.trim(rest) ~= "" then
        consume(rest, src)
      end
      return
    end

    local top = stack[#stack]
    if top.pending then
      if vim.trim(text) == "" then
        return
      end
      top.pending = nil
      local body = text:match "^%s*<[sS][uU][mM][mM][aA][rR][yY][^>]*>(.*)$"
      if body then
        top.raw, summary = "", top
        return consume(body, src)
      end
    end

    local before, after = text:match "^(.-)</[dD][eE][tT][aA][iI][lL][sS]>(.*)$"
    if before and #stack > 1 then
      if vim.trim(before) ~= "" then
        push_line(before, src)
      end
      stack[#stack].pending = nil
      stack[#stack] = nil
      if vim.trim(after) ~= "" then
        consume(after, src)
      end
      return
    end

    push_line(text, src)
  end

  for i, line in ipairs(lines) do
    consume(line, i)
  end
  if summary then
    summary.summary = summary_text(summary.raw)
    summary.raw = nil
  end
  for _, node in ipairs(stack) do
    node.pending = nil
  end
  return root.children
end

return M
