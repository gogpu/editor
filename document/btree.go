package document

import (
	"bytes"
	"math"
	"unicode/utf8"
)

// maxFanout is the maximum number of children per internal node and pieces
// per leaf node (Zed SumTree: 2 * TREE_BASE where TREE_BASE = 6).
const maxFanout = 12

// underflowThreshold is the child count below which a seam node is merged with
// or redistributed into its neighbor during concat. Minimum fill is not
// enforced anywhere else, matching Zed.
const underflowThreshold = maxFanout / 2

// maxTreeHeight bounds the cursor path stack. With fanout 12 a 2 GiB document
// of minimal pieces stays below height 10.
const maxTreeHeight = 32

// bias selects boundary behavior when seeking by a summary dimension,
// following Zed's Bias::Left / Bias::Right.
type bias uint8

const (
	biasLeft bias = iota
	biasRight
)

// treeRef points at a tree root: a leaf index when isLeaf is true, an internal
// node index otherwise. root == -1 with isLeaf true is the internal empty tree
// sentinel; published Texts always materialize an empty leaf instead.
type treeRef struct {
	root   int32
	isLeaf bool
}

// emptyTreeRef returns the sentinel for an empty tree.
func emptyTreeRef() treeRef {
	return treeRef{root: -1, isLeaf: true}
}

// treeOps performs structural tree operations over a store and arena. Callers
// must serialize writers: Text.edit holds store.mu and arena.mu for the whole
// operation, while Load and Compact own their fresh store/arena exclusively.
type treeOps struct {
	s *store
	a *arena
}

// leaf returns the leaf node at idx.
func (o *treeOps) leaf(idx int32) *leafNode {
	return o.a.leafAt(idx)
}

// internal returns the internal node at idx.
func (o *treeOps) internal(idx int32) *internalNode {
	return o.a.internalAt(idx)
}

// height returns the height of tr (leaves have height 0).
func (o *treeOps) height(tr treeRef) uint8 {
	if tr.isLeaf {
		return 0
	}
	return o.internal(tr.root).height
}

// isEmpty reports whether tr carries no content.
func (o *treeOps) isEmpty(tr treeRef) bool {
	if tr.root < 0 {
		return true
	}
	if tr.isLeaf {
		return o.leaf(tr.root).count == 0
	}
	return false
}

// summary returns the aggregated summary of tr.
func (o *treeOps) summary(tr treeRef) summary {
	if tr.root < 0 {
		return summary{}
	}
	if tr.isLeaf {
		return leafSummary(o.leaf(tr.root))
	}
	return internalSummary(o.internal(tr.root))
}

// leafSummary sums the cached summaries of a leaf's pieces.
func leafSummary(n *leafNode) summary {
	var s summary
	for i := 0; i < int(n.count); i++ {
		s.add(n.items[i].summary)
	}
	return s
}

// internalSummary sums the cached summaries of an internal node's children.
func internalSummary(n *internalNode) summary {
	var s summary
	for i := 0; i < int(n.count); i++ {
		s.add(n.child[i].summary)
	}
	return s
}

// collapse replaces a root internal node with a single child until the root is
// a leaf or has at least two children.
func (o *treeOps) collapse(tr treeRef) treeRef {
	for !tr.isLeaf {
		n := o.internal(tr.root)
		if n.count != 1 {
			break
		}
		tr = treeRef{root: n.child[0].index, isLeaf: n.height == 1}
	}
	return tr
}

// childTreeRef returns the tree reference of child i of n.
func childTreeRef(n *internalNode, i int) treeRef {
	return treeRef{root: n.child[i].index, isLeaf: n.height == 1}
}

// makeLeafNode builds a leaf node from pieces and their cached summaries. An
// empty piece slice produces the empty leaf (count 0).
func (o *treeOps) makeLeafNode(pieces []piece) leafNode {
	if len(pieces) > maxFanout {
		panic("document: leaf overflow")
	}
	n := leafNode{count: toUint8(len(pieces))}
	for i, p := range pieces {
		n.items[i].piece = p
		n.items[i].summary = o.s.pieceSummary(p)
	}
	return n
}

// newLeaf allocates a leaf tree from pieces; it returns the empty sentinel for
// an empty slice.
func (o *treeOps) newLeaf(pieces []piece) treeRef {
	if len(pieces) == 0 {
		return emptyTreeRef()
	}
	node := o.makeLeafNode(pieces)
	idx := o.a.allocLeafLocked(&node)
	return treeRef{root: idx, isLeaf: true}
}

// newInternalNode allocates an internal node with the given height and children.
func (o *treeOps) newInternalNode(height uint8, children []treeRef, sums []summary) treeRef {
	if len(children) == 0 || len(children) > maxFanout || len(children) != len(sums) {
		panic("document: invalid internal node children")
	}
	node := internalNode{height: height, count: toUint8(len(children))}
	for i := range children {
		node.child[i].index = children[i].root
		node.child[i].summary = sums[i]
	}
	idx := o.a.allocInternalLocked(node)
	return treeRef{root: idx, isLeaf: false}
}

// build bulk-builds a packed tree bottom-up from pieces: 12 pieces per leaf,
// 12 children per internal node (Zed SumTree::from_iter).
func (o *treeOps) build(pieces []piece) treeRef {
	if len(pieces) == 0 {
		return emptyTreeRef()
	}
	level := make([]treeRef, 0, (len(pieces)+maxFanout-1)/maxFanout)
	for start := 0; start < len(pieces); start += maxFanout {
		end := min(start+maxFanout, len(pieces))
		level = append(level, o.newLeaf(pieces[start:end]))
	}
	height := uint8(1)
	for len(level) > 1 {
		next := make([]treeRef, 0, (len(level)+maxFanout-1)/maxFanout)
		for start := 0; start < len(level); start += maxFanout {
			end := min(start+maxFanout, len(level))
			children := make([]treeRef, end-start)
			sums := make([]summary, end-start)
			for i := start; i < end; i++ {
				children[i-start] = level[i]
				sums[i-start] = o.summary(level[i])
			}
			next = append(next, o.newInternalNode(height, children, sums))
		}
		level = next
		height++
	}
	return level[0]
}

// subPiece returns a piece covering [start, start+length) of p in the same
// chunk, recomputing its line-feed count and the newline rank before the new
// start.
func (o *treeOps) subPiece(p piece, start, length int32) piece {
	out := p
	out.offset = p.offset + start
	out.length = length
	if start > 0 {
		out.lfBefore = p.lfBefore + o.s.countLineFeedsInChunk(p.chunkIdx, p.offset, start)
	}
	out.lfCount = o.s.countLineFeedsInChunk(p.chunkIdx, out.offset, length)
	return out
}

// sliceTree returns a tree covering bytes [from, to), sharing fully covered
// subtrees and allocating nodes only along the boundary paths.
func (o *treeOps) sliceTree(tr treeRef, from, to int32) treeRef {
	if from >= to || o.isEmpty(tr) {
		return emptyTreeRef()
	}
	total := o.summary(tr).bytes
	if from == 0 && to == total {
		return tr
	}
	if tr.isLeaf {
		return o.sliceLeaf(o.leaf(tr.root), from, to)
	}
	node := o.internal(tr.root)
	result := emptyTreeRef()
	var start int32
	for i := 0; i < int(node.count); i++ {
		cb := node.child[i].summary.bytes
		end := start + cb
		if end <= from {
			start = end
			continue
		}
		if start >= to {
			break
		}
		child := childTreeRef(node, i)
		cf := maxInt32(0, from-start)
		ct := minInt32(cb, to-start)
		var part treeRef
		switch {
		case cf == 0 && ct == cb:
			part = child
		case child.isLeaf:
			part = o.sliceLeaf(o.leaf(child.root), cf, ct)
		default:
			part = o.sliceTree(child, cf, ct)
		}
		if !o.isEmpty(part) {
			result = o.concat(result, part)
		}
		start = end
	}
	return result
}

// sliceLeaf returns a leaf covering bytes [from, to) of node.
func (o *treeOps) sliceLeaf(node *leafNode, from, to int32) treeRef {
	if from >= to {
		return emptyTreeRef()
	}
	pieces := make([]piece, 0, int(node.count))
	var pos int32
	for i := 0; i < int(node.count); i++ {
		p := node.items[i].piece
		pe := pos + p.length
		if pe <= from {
			pos = pe
			continue
		}
		if pos >= to {
			break
		}
		s := maxInt32(0, from-pos)
		e := minInt32(p.length, to-pos)
		if s == 0 && e == p.length {
			pieces = append(pieces, p)
		} else {
			pieces = append(pieces, o.subPiece(p, s, e-s))
		}
		pos = pe
	}
	return o.newLeaf(pieces)
}

// split cuts tr at byte offset into two trees with independent packed shapes.
// The byte partition is unique; bias is accepted for symmetry with seek.
func (o *treeOps) split(tr treeRef, offset int32, _ bias) (treeRef, treeRef) {
	if offset < 0 {
		panic("document: split offset out of range")
	}
	if o.isEmpty(tr) {
		if offset != 0 {
			panic("document: split offset out of range")
		}
		return emptyTreeRef(), emptyTreeRef()
	}
	total := o.summary(tr).bytes
	if offset > total {
		panic("document: split offset out of range")
	}
	if offset == 0 {
		return emptyTreeRef(), tr
	}
	if offset == total {
		return tr, emptyTreeRef()
	}
	left, right := o.splitNode(tr, offset)
	return o.collapse(left), o.collapse(right)
}

// splitNode splits a non-empty node strictly inside its byte range, preserving
// node heights (both sides are non-empty in content).
func (o *treeOps) splitNode(tr treeRef, offset int32) (treeRef, treeRef) {
	if tr.isLeaf {
		return o.splitLeaf(o.leaf(tr.root), offset)
	}
	node := o.internal(tr.root)
	var before int32
	for i := 0; i < int(node.count); i++ {
		cb := node.child[i].summary.bytes
		end := before + cb
		if offset >= end {
			before = end
			continue
		}
		if offset == before {
			return o.splitInternalAt(node, i)
		}
		child := childTreeRef(node, i)
		lPart, rPart := o.splitNode(child, offset-before)
		return o.splitInternalInside(node, i, lPart, rPart)
	}
	panic("document: split offset outside node")
}

// splitInternalAt splits an internal node at the boundary before child i.
func (o *treeOps) splitInternalAt(node *internalNode, i int) (treeRef, treeRef) {
	left := o.internalFromRange(node, 0, i)
	right := o.internalFromRange(node, i, int(node.count))
	return left, right
}

// internalFromRange builds a new internal node from children [from, to) of node.
func (o *treeOps) internalFromRange(node *internalNode, from, to int) treeRef {
	n := to - from
	children := make([]treeRef, n)
	sums := make([]summary, n)
	for i := 0; i < n; i++ {
		children[i] = childTreeRef(node, from+i)
		sums[i] = node.child[from+i].summary
	}
	return o.newInternalNode(node.height, children, sums)
}

// splitInternalInside rebuilds an internal node whose child i was split into
// lPart and rPart.
func (o *treeOps) splitInternalInside(node *internalNode, i int, lPart, rPart treeRef) (treeRef, treeRef) {
	count := int(node.count)
	leftChildren := make([]treeRef, 0, count)
	leftSums := make([]summary, 0, count)
	for j := 0; j < i; j++ {
		leftChildren = append(leftChildren, childTreeRef(node, j))
		leftSums = append(leftSums, node.child[j].summary)
	}
	leftChildren = append(leftChildren, lPart)
	leftSums = append(leftSums, o.summary(lPart))
	rightChildren := make([]treeRef, 0, count)
	rightSums := make([]summary, 0, count)
	rightChildren = append(rightChildren, rPart)
	rightSums = append(rightSums, o.summary(rPart))
	for j := i + 1; j < count; j++ {
		rightChildren = append(rightChildren, childTreeRef(node, j))
		rightSums = append(rightSums, node.child[j].summary)
	}
	return o.newInternalNode(node.height, leftChildren, leftSums),
		o.newInternalNode(node.height, rightChildren, rightSums)
}

// splitLeaf splits one leaf at byte offset strictly inside its range.
func (o *treeOps) splitLeaf(node *leafNode, offset int32) (treeRef, treeRef) {
	leftPieces := make([]piece, 0, int(node.count)+1)
	rightPieces := make([]piece, 0, int(node.count)+1)
	var pos int32
	for i := 0; i < int(node.count); i++ {
		p := node.items[i].piece
		pend := pos + p.length
		switch {
		case offset >= pend:
			leftPieces = append(leftPieces, p)
		case offset <= pos:
			rightPieces = append(rightPieces, p)
		default:
			local := offset - pos
			leftPieces = append(leftPieces, o.subPiece(p, 0, local))
			rightPieces = append(rightPieces, o.subPiece(p, local, p.length-local))
		}
		pos = pend
	}
	return o.newLeaf(leftPieces), o.newLeaf(rightPieces)
}

// levelResult is the outcome of packing children into one or two nodes at the
// same height. When split is false, right holds the single result; when split
// is true, left and right are siblings holding the content in order.
type levelResult struct {
	left  treeRef
	right treeRef
	split bool
}

// packLeafPieces packs pieces into one leaf or two sibling leaves.
func (o *treeOps) packLeafPieces(pieces []piece) levelResult {
	if len(pieces) <= maxFanout {
		return levelResult{right: o.newLeaf(pieces)}
	}
	mid := (len(pieces) + 1) / 2
	left := o.newLeaf(pieces[:mid])
	right := o.newLeaf(pieces[mid:])
	return levelResult{left: left, right: right, split: true}
}

// packInternalLevel packs children into one internal node or two siblings.
func (o *treeOps) packInternalLevel(height uint8, children []treeRef, sums []summary) levelResult {
	if len(children) <= maxFanout {
		return levelResult{right: o.newInternalNode(height, children, sums)}
	}
	mid := (len(children) + 1) / 2
	left := o.newInternalNode(height, children[:mid], sums[:mid])
	right := o.newInternalNode(height, children[mid:], sums[mid:])
	return levelResult{left: left, right: right, split: true}
}

// underflowing reports whether a node has fewer than underflowThreshold
// children. Only used for seam repair during concat.
func (o *treeOps) underflowing(tr treeRef) bool {
	if tr.isLeaf {
		return o.leaf(tr.root).count < underflowThreshold
	}
	return o.internal(tr.root).count < underflowThreshold
}

// appendLargeResult is the outcome of appending a small tree to the front of a
// large tree. When hasLeft is true, left and tree are siblings at the large
// tree's height holding the content in order; otherwise tree holds it all.
type appendLargeResult struct {
	tree    treeRef
	left    treeRef
	hasLeft bool
}

// appendLarge appends small (height <= large height) before large, repairing
// an underflowing seam node by merging or redistributing it.
func (o *treeOps) appendLarge(small, large treeRef) appendLargeResult {
	hs, hl := o.height(small), o.height(large)
	if hs == hl {
		if !o.underflowing(small) {
			return appendLargeResult{tree: large, left: small, hasLeft: true}
		}
		lvl := o.mergeNodes(small, large)
		if lvl.split {
			return appendLargeResult{tree: lvl.right, left: lvl.left, hasLeft: true}
		}
		return appendLargeResult{tree: lvl.right}
	}
	largeNode := o.internal(large.root)
	first := childTreeRef(largeNode, 0)
	sub := o.appendLarge(small, first)
	capacity := int(largeNode.count) + 1
	children := make([]treeRef, 0, capacity)
	sums := make([]summary, 0, capacity)
	if sub.hasLeft {
		children = append(children, sub.left)
		sums = append(sums, o.summary(sub.left))
	}
	children = append(children, sub.tree)
	sums = append(sums, o.summary(sub.tree))
	for i := 1; i < int(largeNode.count); i++ {
		children = append(children, childTreeRef(largeNode, i))
		sums = append(sums, largeNode.child[i].summary)
	}
	lvl := o.packInternalLevel(largeNode.height, children, sums)
	if lvl.split {
		return appendLargeResult{tree: lvl.right, left: lvl.left, hasLeft: true}
	}
	return appendLargeResult{tree: lvl.right}
}

// mergeNodes merges two non-empty trees of equal height (small before large),
// splitting at the midpoint when the combined children exceed maxFanout.
func (o *treeOps) mergeNodes(small, large treeRef) levelResult {
	if small.isLeaf {
		sn := o.leaf(small.root)
		ln := o.leaf(large.root)
		pieces := make([]piece, 0, int(sn.count)+int(ln.count))
		for i := 0; i < int(sn.count); i++ {
			pieces = append(pieces, sn.items[i].piece)
		}
		for i := 0; i < int(ln.count); i++ {
			pieces = append(pieces, ln.items[i].piece)
		}
		return o.packLeafPieces(pieces)
	}
	sn := o.internal(small.root)
	ln := o.internal(large.root)
	children := make([]treeRef, 0, int(sn.count)+int(ln.count))
	sums := make([]summary, 0, int(sn.count)+int(ln.count))
	for i := 0; i < int(sn.count); i++ {
		children = append(children, childTreeRef(sn, i))
		sums = append(sums, sn.child[i].summary)
	}
	for i := 0; i < int(ln.count); i++ {
		children = append(children, childTreeRef(ln, i))
		sums = append(sums, ln.child[i].summary)
	}
	return o.packInternalLevel(sn.height, children, sums)
}

// pushResult is the outcome of appending a tree to the right end of a tree of
// at least its height. When hasSplit is true, newA and split are siblings at
// the left tree's height holding the content in order.
type pushResult struct {
	newA     treeRef
	split    treeRef
	hasSplit bool
}

// concat joins two trees in order with seam repair and root collapse.
func (o *treeOps) concat(a, b treeRef) treeRef {
	if o.isEmpty(a) {
		return b
	}
	if o.isEmpty(b) {
		return a
	}
	ha, hb := o.height(a), o.height(b)
	if ha < hb {
		res := o.appendLarge(a, b)
		if res.hasLeft {
			return o.fromChildTrees(res.left, res.tree)
		}
		return o.collapse(res.tree)
	}
	res := o.pushTree(a, b)
	if res.hasSplit {
		return o.fromChildTrees(res.newA, res.split)
	}
	return o.collapse(res.newA)
}

// fromChildTrees wraps two equal-height sibling trees in a new root.
func (o *treeOps) fromChildTrees(left, right treeRef) treeRef {
	if o.height(left) != o.height(right) {
		panic("document: sibling trees have different heights")
	}
	children := []treeRef{left, right}
	sums := []summary{o.summary(left), o.summary(right)}
	return o.newInternalNode(o.height(left)+1, children, sums)
}

// pushTree appends b to the right end of a (height(a) >= height(b)).
func (o *treeOps) pushTree(a, b treeRef) pushResult {
	ha, hb := o.height(a), o.height(b)
	var lvl levelResult
	if ha == 0 {
		an := o.leaf(a.root)
		bn := o.leaf(b.root)
		pieces := make([]piece, 0, int(an.count)+int(bn.count))
		for i := 0; i < int(an.count); i++ {
			pieces = append(pieces, an.items[i].piece)
		}
		for i := 0; i < int(bn.count); i++ {
			pieces = append(pieces, bn.items[i].piece)
		}
		lvl = o.packLeafPieces(pieces)
	} else {
		an := o.internal(a.root)
		switch {
		case ha-hb == 0:
			lvl = o.combineInternal(an, o.internal(b.root))
		case ha-hb == 1 && !o.underflowing(b):
			lvl = o.appendInternalChild(an, b)
		default:
			lvl = o.appendIntoLastChild(an, b)
		}
	}
	if lvl.split {
		return pushResult{newA: lvl.left, split: lvl.right, hasSplit: true}
	}
	return pushResult{newA: lvl.right}
}

// combineInternal concatenates the child lists of two same-height internals.
func (o *treeOps) combineInternal(an, bn *internalNode) levelResult {
	children := make([]treeRef, 0, int(an.count)+int(bn.count))
	sums := make([]summary, 0, int(an.count)+int(bn.count))
	for i := 0; i < int(an.count); i++ {
		children = append(children, childTreeRef(an, i))
		sums = append(sums, an.child[i].summary)
	}
	for i := 0; i < int(bn.count); i++ {
		children = append(children, childTreeRef(bn, i))
		sums = append(sums, bn.child[i].summary)
	}
	return o.packInternalLevel(an.height, children, sums)
}

// appendInternalChild appends b as one more child of an.
func (o *treeOps) appendInternalChild(an *internalNode, b treeRef) levelResult {
	capacity := int(an.count) + 1
	children := make([]treeRef, 0, capacity)
	sums := make([]summary, 0, capacity)
	for i := 0; i < int(an.count); i++ {
		children = append(children, childTreeRef(an, i))
		sums = append(sums, an.child[i].summary)
	}
	children = append(children, b)
	sums = append(sums, o.summary(b))
	return o.packInternalLevel(an.height, children, sums)
}

// appendIntoLastChild recurses pushTree into the last child of an.
func (o *treeOps) appendIntoLastChild(an *internalNode, b treeRef) levelResult {
	last := int(an.count) - 1
	sub := o.pushTree(childTreeRef(an, last), b)
	capacity := int(an.count) + 1
	children := make([]treeRef, 0, capacity)
	sums := make([]summary, 0, capacity)
	for i := 0; i < last; i++ {
		children = append(children, childTreeRef(an, i))
		sums = append(sums, an.child[i].summary)
	}
	children = append(children, sub.newA)
	sums = append(sums, o.summary(sub.newA))
	if sub.hasSplit {
		children = append(children, sub.split)
		sums = append(sums, o.summary(sub.split))
	}
	return o.packInternalLevel(an.height, children, sums)
}

// seekResult identifies the piece found by a dimension seek and the cumulative
// summary of all pieces before it.
type seekResult struct {
	leaf   int32
	slot   int
	piece  piece
	before summary
}

// seek descends greedily by cached child summaries. BiasLeft stops on the item
// that ends at target; BiasRight moves to the next item (Zed Cursor::seek).
func (v nodeView) seek(root int32, rootIsLeaf bool, d dim, target int32, b bias) (seekResult, bool) {
	if root < 0 {
		return seekResult{}, false
	}
	var before summary
	if rootIsLeaf {
		return v.seekLeaf(root, d, target, b, before)
	}
	cur := root
	for {
		node := v.internal(cur)
		// Scan with a scalar accumulator over the requested dimension only;
		// the full summary of skipped children is folded into before once the
		// chosen child is known.
		rel := target - before.at(d)
		chosen := -1
		var cum int32
		for i := 0; i < int(node.count); i++ {
			end := cum + node.child[i].summary.at(d)
			if rel < end || (rel == end && b == biasLeft) {
				chosen = i
				break
			}
			cum = end
		}
		if chosen < 0 {
			return seekResult{}, false
		}
		for i := 0; i < chosen; i++ {
			before.add(node.child[i].summary)
		}
		child := node.child[chosen].index
		if node.height == 1 {
			return v.seekLeaf(child, d, target, b, before)
		}
		cur = child
	}
}

// seekLeaf finishes a seek inside one leaf.
func (v nodeView) seekLeaf(leafIdx int32, d dim, target int32, b bias, before summary) (seekResult, bool) {
	node := v.leaf(leafIdx)
	rel := target - before.at(d)
	var cum int32
	for i := 0; i < int(node.count); i++ {
		item := &node.items[i]
		end := cum + item.summary.at(d)
		if rel < end || (rel == end && b == biasLeft) {
			for j := 0; j < i; j++ {
				before.add(node.items[j].summary)
			}
			return seekResult{leaf: leafIdx, slot: i, piece: item.piece, before: before}, true
		}
		cum = end
	}
	return seekResult{}, false
}

// editSpec is one replacement in original-document coordinates. Insert must be
// EOL-normalised valid UTF-8; specs must be sorted and non-overlapping.
type editSpec struct {
	from   int
	to     int
	insert []byte
}

// validateEdits enforces the entry-point contract of Text.edit.
func validateEdits(t *Text, specs []editSpec) {
	prevEnd := 0
	newLen := int64(t.Len())
	for _, sp := range specs {
		if sp.from < 0 || sp.to < sp.from || sp.to > t.Len() {
			panic("document: edit range out of bounds")
		}
		if sp.from < prevEnd {
			panic("document: edits must be sorted and non-overlapping")
		}
		t.checkRuneBoundary(sp.from)
		t.checkRuneBoundary(sp.to)
		if len(sp.insert) > 0 && (bytes.IndexByte(sp.insert, '\r') >= 0 || !utf8.Valid(sp.insert)) {
			panic("document: inserted text must be valid UTF-8 without carriage returns")
		}
		newLen += int64(len(sp.insert)) - int64(sp.to-sp.from)
		if newLen < 0 || newLen > math.MaxInt32 {
			panic("document: edit exceeds the 2 GiB document limit")
		}
		prevEnd = sp.to
	}
}

// edit applies sorted non-overlapping replacements in one left-to-right pass
// and returns a new Text with a fresh version. It is the internal primitive
// behind ChangeSet.Apply (Phase 1b).
func (t *Text) edit(specs []editSpec) *Text {
	validateEdits(t, specs)
	if len(specs) == 0 {
		return t
	}
	s, a := t.s, t.a
	s.mu.Lock()
	a.mu.Lock()
	defer a.mu.Unlock()
	defer s.mu.Unlock()
	o := treeOps{s: s, a: a}
	var tree treeRef
	if tr, ok := o.tryLeafFastPath(t, specs); ok {
		tree = tr
	} else {
		tree = o.editGeneral(t, specs)
	}
	version := s.lin.next.Add(1)
	return newTextLocked(s, a, tree, version)
}

// editGeneral processes edits left-to-right, sharing untouched subtrees.
func (o *treeOps) editGeneral(base *Text, specs []editSpec) treeRef {
	result := emptyTreeRef()
	baseTree := treeRef{root: base.root, isLeaf: base.rootIsLeaf}
	pos := 0
	for _, sp := range specs {
		if sp.from > pos {
			part := o.sliceTree(baseTree, toInt32(pos), toInt32(sp.from))
			result = o.concat(result, part)
		}
		if len(sp.insert) > 0 {
			if extended, ok := o.extendLast(result, sp.insert); ok {
				result = extended
			} else {
				pieces := o.appendInsertSegments(nil, sp.insert)
				result = o.concat(result, o.build(pieces))
			}
		}
		pos = sp.to
	}
	if pos < base.Len() {
		part := o.sliceTree(baseTree, toInt32(pos), toInt32(base.Len()))
		result = o.concat(result, part)
	}
	return o.collapse(result)
}

// pathFrame records the internal node and child slot followed on a path to a leaf.
type pathFrame struct {
	node  int32
	child int
}

// locateLeaf returns the leaf index containing offset, the byte offset at
// which that leaf starts, and the internal-node path to its parent. For
// offset == Len it selects the last leaf.
func (t *Text) locateLeaf(offset int) (int32, int, []pathFrame) {
	if t.rootIsLeaf {
		return t.root, 0, nil
	}
	v := t.view()
	target := toInt32(offset)
	cur := t.root
	var nodeStart int32
	frames := make([]pathFrame, 0, maxTreeHeight)
	for {
		n := v.internal(cur)
		var before int32
		chosen := int(n.count) - 1
		for i := 0; i < int(n.count); i++ {
			cb := n.child[i].summary.bytes
			if target < nodeStart+before+cb || i == int(n.count)-1 {
				chosen = i
				break
			}
			before += cb
		}
		frames = append(frames, pathFrame{node: cur, child: chosen})
		nodeStart += before
		child := n.child[chosen].index
		if n.height == 1 {
			return child, int(nodeStart), frames
		}
		cur = child
	}
}

// tryLeafFastPath applies edits that stay inside a single leaf by copying only
// that leaf and its ancestors (O(depth)). It fails when the edits touch more
// than one leaf or the resulting leaf would overflow.
func (o *treeOps) tryLeafFastPath(base *Text, specs []editSpec) (treeRef, bool) {
	leafIdx, leafStart, frames := base.locateLeaf(specs[0].from)
	leaf := base.view().leaf(leafIdx)
	leafBytes := int(leafSummary(leaf).bytes)
	leafEnd := leafStart + leafBytes
	for _, sp := range specs {
		if sp.from < leafStart || sp.to > leafEnd {
			return treeRef{}, false
		}
	}
	if leafStart > 0 && specs[0].from == leafStart && len(specs[0].insert) > 0 {
		// Insertion at a leaf boundary may coalesce with the previous leaf's last
		// piece; the general path handles that through extendLast.
		return treeRef{}, false
	}
	if o.estimateLeafPieces(leaf, leafStart, leafBytes, specs) > maxFanout {
		return treeRef{}, false
	}
	out := make([]piece, 0, int(leaf.count)+len(specs))
	cursor := int32(0)
	for _, sp := range specs {
		from := toInt32(sp.from - leafStart)
		to := toInt32(sp.to - leafStart)
		out = o.appendLeafRange(leaf, cursor, from, out)
		out = o.addInsert(out, sp.insert)
		cursor = to
	}
	out = o.appendLeafRange(leaf, cursor, toInt32(leafBytes), out)
	if len(out) == 0 && !base.rootIsLeaf {
		return treeRef{}, false
	}
	node := o.makeLeafNode(out)
	newLeafIdx := o.a.allocLeafLocked(&node)
	return o.rebuildPath(frames, newLeafIdx), true
}

// estimateLeafPieces is an upper bound on the pieces the fast path would build;
// checking it before allocating keeps a large insert from wasting add chunks
// before falling back to the general path.
func (o *treeOps) estimateLeafPieces(leaf *leafNode, leafStart, leafBytes int, specs []editSpec) int {
	total := 0
	prev := 0
	for _, sp := range specs {
		from := sp.from - leafStart
		to := sp.to - leafStart
		total += countRetainedFragments(leaf, prev, from)
		total += insertPieceCount(sp.insert)
		prev = to
	}
	total += countRetainedFragments(leaf, prev, leafBytes)
	return total
}

// countRetainedFragments counts leaf pieces overlapping local bytes [from, to).
func countRetainedFragments(leaf *leafNode, from, to int) int {
	if from >= to {
		return 0
	}
	f := toInt32(from)
	t := toInt32(to)
	var pos int32
	count := 0
	for i := 0; i < int(leaf.count); i++ {
		p := leaf.items[i].piece
		pe := pos + p.length
		if pe <= f {
			pos = pe
			continue
		}
		if pos >= t {
			break
		}
		count++
		pos = pe
	}
	return count
}

// insertPieceCount returns how many pieces appendInsertSegments will create.
func insertPieceCount(data []byte) int {
	count := 0
	for len(data) > 0 {
		count++
		take := len(data)
		if take > chunkSize {
			take = chunkSize
			for take > 0 && !utf8.RuneStart(data[take]) {
				take--
			}
			if take == 0 {
				panic("document: invalid UTF-8 at chunk boundary")
			}
		}
		data = data[take:]
	}
	return count
}

// appendLeafRange appends pieces of leaf covering local bytes [from, to) to out.
func (o *treeOps) appendLeafRange(leaf *leafNode, from, to int32, out []piece) []piece {
	if from >= to {
		return out
	}
	var pos int32
	for i := 0; i < int(leaf.count); i++ {
		p := leaf.items[i].piece
		pe := pos + p.length
		if pe <= from {
			pos = pe
			continue
		}
		if pos >= to {
			break
		}
		s := maxInt32(0, from-pos)
		e := minInt32(p.length, to-pos)
		if s == 0 && e == p.length {
			out = append(out, p)
		} else {
			out = append(out, o.subPiece(p, s, e-s))
		}
		pos = pe
	}
	return out
}

// addInsert appends pieces for data to out, coalescing into the previous piece
// when it lies in the current add chunk and ends exactly at store.used.
func (o *treeOps) addInsert(out []piece, data []byte) []piece {
	if len(data) == 0 {
		return out
	}
	if len(out) > 0 {
		last := out[len(out)-1]
		if last.kind == kindText {
			if chunkIdx, off, ok := o.s.tryExtendLocked(last.chunkIdx, last.offset+last.length, toInt32(len(data))); ok {
				last.lfCount += o.s.writeTextLocked(chunkIdx, off, data)
				last.length += toInt32(len(data))
				out[len(out)-1] = last
				return out
			}
		}
	}
	return o.appendInsertSegments(out, data)
}

// appendInsertSegments writes data into add chunks as one or more pieces,
// splitting a rune-aligned insert larger than chunkSize and never splitting a
// rune at a chunk boundary.
func (o *treeOps) appendInsertSegments(out []piece, data []byte) []piece {
	for len(data) > 0 {
		n := len(data)
		if n > chunkSize {
			n = chunkSize
			for n > 0 && !utf8.RuneStart(data[n]) {
				n--
			}
			if n == 0 {
				panic("document: invalid UTF-8 at chunk boundary")
			}
		}
		seg := data[:n]
		chunkIdx, off := o.s.reserveLocked(toInt32(n))
		lfBefore := o.s.newlineCountLocked(chunkIdx)
		lf := o.s.writeTextLocked(chunkIdx, off, seg)
		out = append(out, piece{
			chunkIdx: chunkIdx,
			offset:   off,
			length:   toInt32(n),
			lfCount:  lf,
			lfBefore: lfBefore,
			kind:     kindText,
		})
		data = data[n:]
	}
	return out
}

// extendLast coalesces data into the last piece of tr when all coalescing
// conditions hold (current add chunk, ends at store.used, insertion at the
// piece's end, fits the chunk). It copies the path down to the last leaf.
func (o *treeOps) extendLast(tr treeRef, data []byte) (treeRef, bool) {
	if len(data) == 0 || o.isEmpty(tr) || len(data) > chunkSize {
		return tr, false
	}
	if tr.isLeaf {
		return o.extendLastLeaf(tr.root, nil, data)
	}
	frames := make([]pathFrame, 0, maxTreeHeight)
	cur := tr.root
	for {
		node := o.internal(cur)
		last := int(node.count) - 1
		frames = append(frames, pathFrame{node: cur, child: last})
		child := node.child[last].index
		if node.height == 1 {
			return o.extendLastLeaf(child, frames, data)
		}
		cur = child
	}
}

// extendLastLeaf extends the final piece of one leaf and rebuilds the path up.
func (o *treeOps) extendLastLeaf(leafIdx int32, frames []pathFrame, data []byte) (treeRef, bool) {
	leaf := o.a.leafAt(leafIdx)
	if leaf.count == 0 {
		return treeRef{}, false
	}
	slot := int(leaf.count) - 1
	p := leaf.items[slot].piece
	if p.kind != kindText {
		return treeRef{}, false
	}
	k := toInt32(len(data))
	chunkIdx, off, ok := o.s.tryExtendLocked(p.chunkIdx, p.offset+p.length, k)
	if !ok {
		return treeRef{}, false
	}
	lf := o.s.writeTextLocked(chunkIdx, off, data)
	addSum := summarizeData(data)
	newPiece := p
	newPiece.length += k
	newPiece.lfCount += lf
	ln := *leaf
	ln.items[slot].piece = newPiece
	ln.items[slot].summary.add(addSum)
	newLeafIdx := o.a.allocLeafLocked(&ln)
	if len(frames) == 0 {
		return treeRef{root: newLeafIdx, isLeaf: true}, true
	}
	return o.rebuildPath(frames, newLeafIdx), true
}

// rebuildPath copies the ancestors in frames with leafIdx substituted at the
// leaf slot, updating summaries along the path.
func (o *treeOps) rebuildPath(frames []pathFrame, leafIdx int32) treeRef {
	if len(frames) == 0 {
		return treeRef{root: leafIdx, isLeaf: true}
	}
	curIdx := leafIdx
	curSum := leafSummary(o.a.leafAt(leafIdx))
	for i := len(frames) - 1; i >= 0; i-- {
		f := frames[i]
		parent := o.a.internalAt(f.node)
		cp := *parent
		cp.child[f.child] = internalChild{index: curIdx, summary: curSum}
		curIdx = o.a.allocInternalLocked(cp)
		curSum = internalSummary(&cp)
	}
	return treeRef{root: curIdx, isLeaf: false}
}
