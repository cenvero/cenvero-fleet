// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using Microsoft.UI.Xaml.Input;
using Windows.System;

namespace Fleet.App.Views;

/// <summary>Finds a server, a playbook or something to do, from anywhere: Ctrl+K.</summary>
public sealed partial class SearchView : UserControl
{
    private DependencyObject? before;

    public SearchView()
    {
        InitializeComponent();
        Controls.Spoken.Follow(Found);
        // The name of a section is nothing to click on.
        Found.ContainerContentChanging += (_, args) => { if (args.Item is Finding finding) (args.ItemContainer.IsHitTestVisible, args.ItemContainer.MinHeight) = (finding.Kind != FindingKind.Head, finding.Kind == FindingKind.Head ? 28 : 34); };
    }

    /// <summary>Everything that can be found.</summary>
    public Func<IEnumerable<Finding>>? Asked { get; set; }

    public void Open(string text)
    {
        if (Visibility == Visibility.Collapsed) before = FocusManager.GetFocusedElement(XamlRoot) as DependencyObject;
        Visibility = Visibility.Visible;
        Words.Text = text;
        Words.SelectionStart = text.Length;
        Look();
        // It has no size yet, and so no focus either.
        DispatcherQueue.TryEnqueue(() => Words.Focus(FocusState.Programmatic));
    }

    public void Close()
    {
        if (Visibility == Visibility.Collapsed) return;
        Visibility = Visibility.Collapsed;
        (before as Control)?.Focus(FocusState.Programmatic);
        before = null;
    }

    private void Look()
    {
        var words = Words.Text.Split(' ', StringSplitOptions.RemoveEmptyEntries);
        bool Fits(Finding f) => Array.TrueForAll(words, w => f.Known.Contains(w, StringComparison.CurrentCultureIgnoreCase));
        List<Finding> all = [.. Asked?.Invoke() ?? []], shown = [];
        void Section(string title, IEnumerable<Finding> some, int most)
        {
            List<Finding> found = [.. some.Take(most)];
            if (found.Count == 0) return;
            shown.Add(new(title));
            shown.AddRange(found);
        }
        List<Finding> servers = [.. all.Where(f => f.Kind == FindingKind.Server && Fits(f)).OrderBy(f => words.Length == 0 ? f.Health == Health.Ok : !f.Title.StartsWith(words[0], StringComparison.CurrentCultureIgnoreCase))];
        Section("Servers", servers, 5);
        // What can be done with the one that was found comes right after it.
        if (words.Length > 0 && servers.FirstOrDefault() is { } first)
        {
            var onIt = all.Where(f => f.Kind == FindingKind.OnServer && f.Server == first.Title).ToList();
            Section($"On {first.Title}", onIt, 8);
        }
        // Words can also be about both: "restart web".
        if (words.Length > 1) Section("To do", all.Where(f => f.Kind == FindingKind.OnServer && Fits(f) && f.Server != servers.FirstOrDefault()?.Title), 5);
        Section(words.Length == 0 || servers.Count == 0 ? "To do" : "Elsewhere", all.Where(f => f.Kind == FindingKind.Else && Fits(f)), servers.Count == 0 ? 10 : 6);
        Found.ItemsSource = shown;
        Found.SelectedIndex = shown.FindIndex(f => f.Kind != FindingKind.Head);
        (Found.Visibility, Nothing.Visibility) = shown.Count > 0 ? (Visibility.Visible, Visibility.Collapsed) : (Visibility.Collapsed, Visibility.Visible);
    }

    private void Do(object? item)
    {
        if (item is not Finding { Kind: not FindingKind.Head } finding) return;
        Close();
        finding.Do();
    }

    private void Typed(object sender, TextChangedEventArgs args) => Look();
    private void Clicked(object sender, ItemClickEventArgs args) => Do(args.ClickedItem);

    private void Key(object sender, KeyRoutedEventArgs args)
    {
        switch (args.Key)
        {
            case VirtualKey.Escape: Close(); break;
            case VirtualKey.Enter: Do(Found.SelectedItem); break;
            case VirtualKey.Down: Choose(1); break;
            case VirtualKey.Up: Choose(-1); break;
            default: return;
        }
        args.Handled = true;
    }

    private void Choose(int step)
    {
        if (Found.Items.Count == 0 || Found.SelectedIndex < 0) return;
        var at = Found.SelectedIndex;
        do at = (at + step + Found.Items.Count) % Found.Items.Count; while (Found.Items[at] is Finding { Kind: FindingKind.Head });
        Found.SelectedIndex = at;
        Found.ScrollIntoView(Found.SelectedItem);
    }

    private void Outside(object sender, TappedRoutedEventArgs args) => Close();
    private void Inside(object sender, TappedRoutedEventArgs args) => args.Handled = true;
}
