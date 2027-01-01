//go:build windows

package main

import (
	"errors"
	"fmt"
)

func runUndoCLI(e *undoEngine, args []string) error {
	if len(args) == 1 && args[0] == "--list-undo" {
		list, err := e.ListUndoableTurns("", 0)
		if err != nil {
			return err
		}
		for _, m := range list {
			fmt.Printf("%s\t%q\n", m.TurnID, RedactOutgoingText(m.Summary))
			for _, tx := range m.Txs {
				if tx.TxID != m.TurnID {
					fmt.Printf("  %s\t%q\n", tx.TxID, RedactOutgoingText(tx.Summary))
				}
			}
		}
		return nil
	}
	if len(args) == 2 && args[0] == "--restore" {
		var result restoreResult
		var err error
		if txPattern.MatchString(args[1]) {
			result, err = e.Restore(args[1])
		} else {
			var turn restoreTurnResult
			turn, err = e.RestoreTurn(args[1])
			result = turn.restoreResult
			result.TxID = args[1]
		}
		if err != nil {
			return err
		}
		fmt.Printf("%s restored=%d conflicts=%d\n", result.TxID, result.Restored, len(result.Conflicts))
		for _, c := range result.Conflicts {
			fmt.Printf("conflict #%d saved=%q\n", c.OpIndex, c.SavedAs)
		}
		return nil
	}
	return errors.New("usage: --list-undo | --restore <turn_id|tx_id>")
}
